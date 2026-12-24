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

// DB is an open database. It has one connection, so transactions run one at
// a time.
type DB struct {
	sql *sql.DB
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
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}

	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if privateErr := makePrivate(path); privateErr != nil {
		return nil, fmt.Errorf("open database: %w", privateErr)
	}

	handle, err := sql.Open(driverName, dataSource(path))
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	handle.SetMaxOpenConns(1)

	if err := prepare(ctx, handle); err != nil {
		return nil, errors.Join(fmt.Errorf("open database %s: %w", path, err), handle.Close())
	}

	return &DB{sql: handle}, nil
}

// makePrivate leaves a regular file at path that only its owner can access.
// SQLite would create the file readable by everyone, and it gives a journal
// the permissions of the database.
func makePrivate(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}

	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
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
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "secure_delete(1)"},
	}
	source := url.URL{Scheme: "file", Path: path, RawQuery: settings.Encode()}
	return source.String()
}

// prepare checks the database before it writes anything, then brings it to
// the current journal mode and schema.
func prepare(ctx context.Context, handle *sql.DB) error {
	if err := checkContent(ctx, handle); err != nil {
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

// Close refuses new transactions and closes the database once the running one
// has ended. When ctx ends first, Close returns its error, and the connection
// closes with that transaction.
func (db *DB) Close(ctx context.Context) error {
	conn, err := db.sql.Conn(ctx)
	if err != nil {
		return errors.Join(fmt.Errorf("close database: %w", err), db.sql.Close())
	}
	return errors.Join(db.sql.Close(), conn.Close())
}
