package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/sqlite"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

const (
	migrationsDir = "migrations"
	intact        = "ok"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// checkContent refuses a database that the migrations did not leave in a
// complete state. It only reads, because golang-migrate takes a database
// whose version it cannot read for a new one and writes to it. A database
// that holds nothing is new, unless from refuses that.
func checkContent(ctx context.Context, handle *sql.DB, from origin) error {
	var verdict string
	if err := handle.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&verdict); err != nil {
		return fmt.Errorf("check integrity: %w", err)
	}
	if verdict != intact {
		return fmt.Errorf("the file is damaged: %s", verdict)
	}

	var objects int
	if err := handle.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	if objects == 0 {
		if from == existingOnly {
			return errors.New("the file holds no schema")
		}
		return nil
	}

	// golang-migrate reads one row and ignores any other.
	var records int
	if err := handle.QueryRowContext(ctx, "SELECT count(*) FROM "+sqlite.DefaultMigrationsTable).Scan(&records); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if records != 1 {
		return fmt.Errorf("the file holds %d version records and needs exactly one", records)
	}

	var version uint
	var dirty bool
	if err := handle.QueryRowContext(ctx, "SELECT version, dirty FROM "+sqlite.DefaultMigrationsTable).Scan(&version, &dirty); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if dirty {
		return fmt.Errorf("the migration to schema version %d did not finish", version)
	}

	return checkSchema(ctx, handle, version)
}

// checkSchema refuses a database that lacks a table or an index of version,
// or that defines one differently.
func checkSchema(ctx context.Context, handle *sql.DB, version uint) error {
	expected, err := expectedSchema(ctx, version)
	if err != nil {
		return err
	}

	stored, err := readSchema(ctx, handle)
	if err != nil {
		return err
	}

	for name, definition := range expected {
		if stored[name] != definition {
			return fmt.Errorf("%s is missing or differs from schema version %d", name, version)
		}
	}
	return nil
}

// expectedSchema migrates an empty database in memory to version and reads
// what the migrations made of it.
func expectedSchema(ctx context.Context, version uint) (definitions map[string]string, err error) {
	reference, err := sql.Open(driverName, ":memory:")
	if err != nil {
		return nil, fmt.Errorf("open reference schema: %w", err)
	}
	defer func() { err = errors.Join(err, reference.Close()) }()
	// Each connection to :memory: is a database of its own.
	reference.SetMaxOpenConns(1)

	migrator, err := newMigrator(reference)
	if err != nil {
		return nil, err
	}

	err = migrator.Migrate(version)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("schema version %d is unknown to this release; a newer release may have written it", version)
	}
	if err != nil {
		return nil, fmt.Errorf("build reference schema: %w", err)
	}

	return readSchema(ctx, reference)
}

// readSchema returns the SQL that defines each table and index, by name. It
// leaves out golang-migrate's own table.
func readSchema(ctx context.Context, handle *sql.DB) (definitions map[string]string, err error) {
	rows, err := handle.QueryContext(ctx,
		"SELECT name, sql FROM sqlite_schema WHERE sql IS NOT NULL AND tbl_name <> ?", sqlite.DefaultMigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("read schema: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()

	definitions = map[string]string{}
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			return nil, fmt.Errorf("read schema: %w", err)
		}
		definitions[name] = definition
	}
	return definitions, rows.Err()
}

func migrateUp(handle *sql.DB) error {
	migrator, err := newMigrator(handle)
	if err != nil {
		return err
	}
	if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate schema: %w", err)
	}
	return nil
}

// newMigrator applies the embedded migrations to handle. It is never closed,
// because that would close handle.
func newMigrator(handle *sql.DB) (*migrate.Migrate, error) {
	files, err := iofs.New(migrationFiles, migrationsDir)
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}

	target, err := sqlite.WithInstance(handle, &sqlite.Config{})
	if err != nil {
		return nil, fmt.Errorf("prepare migrations: %w", err)
	}

	migrator, err := migrate.NewWithInstance("iofs", files, driverName, target)
	if err != nil {
		return nil, fmt.Errorf("prepare migrations: %w", err)
	}
	return migrator, nil
}
