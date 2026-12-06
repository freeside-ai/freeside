package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
)

func CopyDatabaseFile(ctx context.Context, src, dst string) error {
	db, err := openSchemaAgnostic(src)
	if err != nil {
		return fmt.Errorf("copy database: %w", err)
	}
	defer func() { _ = db.Close() }()

	file, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // caller-owned copy path
	if err != nil {
		return fmt.Errorf("copy database: create %s: %w", dst, err)
	}
	if err := file.Close(); err != nil {
		return errors.Join(fmt.Errorf("copy database: create %s: %w", dst, err), os.Remove(dst))
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		return errors.Join(fmt.Errorf("copy database into %s: %w", dst, err), os.Remove(dst))
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return errors.Join(fmt.Errorf("copy database: restrict %s: %w", dst, err), os.Remove(dst))
	}
	return nil
}

func ReadSchemaVersion(ctx context.Context, path string) (int, error) {
	db, err := openSchemaAgnostic(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	var ledgers int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).
		Scan(&ledgers); err != nil {
		return 0, fmt.Errorf("schema version: %w", err)
	}
	if ledgers == 0 {
		return 0, nil
	}
	var version int
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("schema version: %w", err)
	}
	return version, nil
}

func openSchemaAgnostic(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}
