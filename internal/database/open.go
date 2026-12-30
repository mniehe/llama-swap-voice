// Package database keeps recording metadata in one private SQLite file. It
// owns the file, its schema and its transactions; the rules of a review
// belong to internal/recordings.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sync"
)

const (
	dirMode  = 0o700
	fileMode = 0o600
	// othersAccess is every permission of the group and of other users.
	othersAccess = 0o077

	driverName = "sqlite"
	// rollbackJournal is SQLite's name for its default journal mode, which
	// deletes the journal when a transaction ends.
	rollbackJournal = "delete"
)

var errClosed = errors.New("the database is closed")

// origin says which files an open accepts.
type origin int

const (
	// newOrExisting starts a database when the file is missing or empty.
	newOrExisting origin = iota
	// existingOnly refuses both.
	existingOnly
)

// DB is an open database. It has one connection, so transactions run one at
// a time.
type DB struct {
	sql *sql.DB
	// turn holds one element while a transaction runs, so that Close can wait
	// for its end.
	turn chan struct{}
	// closing is closed when Close begins, and refuses what waits for a turn.
	closing   chan struct{}
	closeOnce sync.Once
}

// Open opens the database file at path, creates it and its directory when
// they are missing, and applies the migrations it lacks. The path is taken
// literally, whatever characters it holds. ctx bounds the checks; a migration
// that has started runs to its end.
//
// Open refuses a file it cannot trust: a damaged one, one whose last
// migration did not finish, one from a newer release and one that is not this
// package's. It leaves the content of a refused file as it was.
func Open(ctx context.Context, path string) (*DB, error) {
	return open(ctx, path, newOrExisting)
}

// OpenExisting is Open for a database that must be there already. It refuses
// a missing file and one that holds no schema, and creates nothing.
func OpenExisting(ctx context.Context, path string) (*DB, error) {
	return open(ctx, path, existingOnly)
}

func open(ctx context.Context, path string, from origin) (*DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}

	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if privateErr := makePrivate(path, from); privateErr != nil {
		return nil, fmt.Errorf("open database: %w", privateErr)
	}

	handle, err := sql.Open(driverName, dataSource(path))
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	handle.SetMaxOpenConns(1)

	if err := prepare(ctx, handle, from); err != nil {
		return nil, errors.Join(fmt.Errorf("open database %s: %w", path, err), handle.Close())
	}

	return &DB{sql: handle, turn: make(chan struct{}, 1), closing: make(chan struct{})}, nil
}

// makePrivate leaves a regular file at path that only its owner can access,
// and creates it unless from refuses that.
// SQLite would create the file readable by everyone, and it gives a journal
// the permissions of the database.
func makePrivate(path string, from origin) error {
	if from == newOrExisting {
		if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
			return fmt.Errorf("create database directory: %w", err)
		}
	}

	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && from == newOrExisting:
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
		if createErr != nil {
			return createErr
		}
		return file.Close()
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", path)
	case info.Mode().Perm()&othersAccess != 0:
		return os.Chmod(path, info.Mode().Perm()&^othersAccess)
	default:
		return nil
	}
}

// dataSource names path to the driver. The settings stand here because the
// driver applies them to each connection that the pool opens.
func dataSource(path string) string {
	settings := url.Values{
		// Without mode=rw SQLite would create a missing file, readable by
		// everyone.
		"mode": {"rw"},
		// A transaction that reads before it writes takes the write lock at
		// its start, or it could fail half way against another process.
		"_txlock": {"immediate"},
		// EXTRA syncs the directory after a commit deletes the journal. With the
		// default, a power loss could bring the journal back and undo a commit
		// that a caller has already acted on by deleting files.
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "secure_delete(1)", "synchronous(EXTRA)"},
	}
	source := url.URL{Scheme: "file", Path: path, RawQuery: settings.Encode()}
	return source.String()
}

// prepare checks the database before it writes anything, then brings it to
// the current journal mode and schema.
func prepare(ctx context.Context, handle *sql.DB, from origin) error {
	if err := checkContent(ctx, handle, from); err != nil {
		return err
	}

	// A file keeps the WAL mode that another program gave it.
	var mode string
	if err := handle.QueryRowContext(ctx, "PRAGMA journal_mode = "+rollbackJournal).Scan(&mode); err != nil {
		return fmt.Errorf("set journal mode: %w", err)
	}
	if mode != rollbackJournal {
		return fmt.Errorf("set journal mode: it stays %q", mode)
	}

	return migrateUp(handle)
}

// WithTx runs fn in one transaction. It commits when fn returns nil, and
// changes nothing when fn returns an error, which it returns. fn must return
// every error a query gives it, and must not call WithTx, which would wait
// for fn's own transaction.
func (db *DB) WithTx(ctx context.Context, fn func(*Queries) error) (err error) {
	select {
	case db.turn <- struct{}{}:
		defer func() { <-db.turn }()
	case <-db.closing:
		return fmt.Errorf("begin transaction: %w", errClosed)
	case <-ctx.Done():
		return fmt.Errorf("begin transaction: %w", ctx.Err())
	}

	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()

	if err := fn(New(tx)); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// Close refuses at once every transaction that does not run yet, and waits
// for the running one to end. When ctx ends first, Close returns its error,
// and the connection closes with that transaction.
func (db *DB) Close(ctx context.Context) error {
	// A transaction that takes a turn after this line finds the pool closed.
	err := db.sql.Close()
	db.closeOnce.Do(func() { close(db.closing) })

	select {
	case db.turn <- struct{}{}:
		<-db.turn
		return err
	case <-ctx.Done():
		return errors.Join(err, fmt.Errorf("close database: %w", ctx.Err()))
	}
}
