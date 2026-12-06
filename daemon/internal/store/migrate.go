package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

var migrationName = regexp.MustCompile(`^([0-9]{4})_[a-z0-9_]+\.sql$`)

const squashedHistoryFile = "squashed_history.txt"

const lastUnsquashedCommit = "b7bd02f71538ef66414ee1874ef378ca9dbf3a0f"

const createSchemaMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    digest     TEXT NOT NULL,
    applied_at TEXT NOT NULL
) STRICT;
`

func migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	if _, err := db.ExecContext(ctx, createSchemaMigrations); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	history, err := loadMigrationHistory(fsys)
	if err != nil {
		return err
	}
	applied, err := appliedMigrations(ctx, db)
	if err != nil {
		return err
	}
	next, err := history.validate(fsys, applied)
	if err != nil {
		return err
	}
	for i := next; i < len(history.files); i++ {
		if err := applyMigration(ctx, db, fsys, history.baseline+i, history.files[i]); err != nil {
			return err
		}
	}
	return nil
}

func requireHead(ctx context.Context, db *sql.DB) error {
	history, err := loadMigrationHistory(migrations.FS)
	if err != nil {
		return err
	}
	applied, err := appliedMigrations(ctx, db)
	if err != nil {
		return err
	}
	if _, err := history.validate(migrations.FS, applied); err != nil {
		return err
	}
	if version := lastVersion(applied); version != history.head() {
		return &SchemaMismatchError{Database: version, Binary: history.head()}
	}
	return nil
}

type migrationHistory struct {
	files    []string
	baseline int
	squashed []appliedMigration
}

func (h migrationHistory) head() int { return h.baseline + len(h.files) - 1 }

func (h migrationHistory) validate(fsys fs.FS, applied []appliedMigration) (int, error) {
	if len(applied) == 0 {
		return 0, nil
	}
	last := lastVersion(applied)
	if last > h.head() {
		return 0, fmt.Errorf("database at schema version %d but this binary's head is %d: binary older than database", last, h.head())
	}
	rest := applied
	switch first := applied[0].version; {
	case h.baseline > 1 && first == 1:
		for i, a := range applied[:min(len(applied), h.baseline)] {
			if want := h.squashed[i]; a.name != want.name || a.digest != want.digest {
				return 0, fmt.Errorf("applied migration %d is %q with digest %s but the squashed history records %q with digest %s: migration history diverged",
					a.version, a.name, a.digest, want.name, want.digest)
			}
		}
		if last < h.baseline {
			return 0, &BelowBaselineError{Database: last, Baseline: h.baseline}
		}
		rest = applied[h.baseline:]
	case first != h.baseline:
		return 0, fmt.Errorf("schema_migrations starts at version %d, want 1 or the baseline %d: migration history diverged", first, h.baseline)
	}
	for _, a := range rest {
		name := h.files[a.version-h.baseline]
		if name != a.name {
			return 0, fmt.Errorf("applied migration %d is %q but the embedded file is %q: migration history diverged", a.version, a.name, name)
		}
		digest, err := fileDigest(fsys, name)
		if err != nil {
			return 0, err
		}
		if digest != a.digest {
			return 0, fmt.Errorf("applied migration %q has digest %s but the embedded file has %s: migration content rewritten", a.name, a.digest, digest)
		}
	}
	return last - h.baseline + 1, nil
}

type BelowBaselineError struct {
	Database, Baseline int
}

func (e *BelowBaselineError) Error() string {
	return fmt.Sprintf("database schema version %d is below migration baseline %d, which this build can't migrate: "+
		"open it first with freesided built from main at %s, which migrates it to %d or later",
		e.Database, e.Baseline, lastUnsquashedCommit, e.Baseline)
}

func fileDigest(fsys fs.FS, name string) (string, error) {
	body, err := fs.ReadFile(fsys, name)
	if err != nil {
		return "", fmt.Errorf("read migration %q: %w", name, err)
	}
	return contentaddr.Sum(body), nil
}

func loadMigrationHistory(fsys fs.FS) (migrationHistory, error) {
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return migrationHistory{}, fmt.Errorf("list migrations: %w", err)
	}
	sort.Strings(names)
	history := migrationHistory{files: names, baseline: 1}
	for i, name := range names {
		version, err := migrationVersion(name)
		if err != nil {
			return migrationHistory{}, err
		}
		if i == 0 {
			history.baseline = version
		}
		if want := history.baseline + i; version != want {
			return migrationHistory{}, fmt.Errorf("migration %q has version %d, want contiguous version %d", name, version, want)
		}
	}
	if history.baseline > 1 {
		history.squashed, err = squashedHistory(fsys, history.baseline)
		if err != nil {
			return migrationHistory{}, err
		}
	}
	return history, nil
}

func migrationVersion(name string) (int, error) {
	m := migrationName.FindStringSubmatch(name)
	if m == nil {
		return 0, fmt.Errorf("migration %q does not match NNNN_description.sql", name)
	}
	version, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("migration %q: %w", name, err)
	}
	return version, nil
}

func squashedHistory(fsys fs.FS, baseline int) ([]appliedMigration, error) {
	body, err := fs.ReadFile(fsys, squashedHistoryFile)
	if err != nil {
		return nil, fmt.Errorf("migrations start at version %d, so %s must list 1 through it: %w", baseline, squashedHistoryFile, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) != baseline {
		return nil, fmt.Errorf("%s has %d lines, want one for each version 1 through %d", squashedHistoryFile, len(lines), baseline)
	}
	rows := make([]appliedMigration, len(lines))
	for i, line := range lines {
		fields := strings.Split(line, " ")
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s line %d is %q, want \"version name digest\"", squashedHistoryFile, i+1, line)
		}
		version, err := strconv.Atoi(fields[0])
		if err != nil || version != i+1 {
			return nil, fmt.Errorf("%s line %d has version %q, want %d", squashedHistoryFile, i+1, fields[0], i+1)
		}
		if named, err := migrationVersion(fields[1]); err != nil || named != version {
			return nil, fmt.Errorf("%s line %d names %q, want a migration file of version %d", squashedHistoryFile, i+1, fields[1], version)
		}
		if _, ok := contentaddr.Parse(fields[2]); !ok {
			return nil, fmt.Errorf("%s line %d has digest %q, want a canonical content address", squashedHistoryFile, i+1, fields[2])
		}
		rows[i] = appliedMigration{version: version, name: fields[1], digest: fields[2]}
	}
	return rows, nil
}

type appliedMigration struct {
	version int
	name    string
	digest  string
}

func lastVersion(applied []appliedMigration) int {
	if len(applied) == 0 {
		return 0
	}
	return applied[len(applied)-1].version
}

func appliedMigrations(ctx context.Context, db *sql.DB) ([]appliedMigration, error) {
	rows, err := db.QueryContext(ctx, `SELECT version, name, digest FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var applied []appliedMigration
	for rows.Next() {
		var a appliedMigration
		if err := rows.Scan(&a.version, &a.name, &a.digest); err != nil {
			return nil, fmt.Errorf("read schema_migrations: %w", err)
		}
		if len(applied) > 0 && a.version != lastVersion(applied)+1 {
			return nil, fmt.Errorf("schema_migrations has version %d after %d: history not contiguous", a.version, lastVersion(applied))
		}
		applied = append(applied, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	return applied, nil
}

type MigrationError struct {
	Name string
	Err  error
}

func (e *MigrationError) Error() string {
	return fmt.Sprintf("migration %q: %v", e.Name, e.Err)
}

func (e *MigrationError) Unwrap() error { return e.Err }

func applyMigration(ctx context.Context, db *sql.DB, fsys fs.FS, version int, name string) error {
	body, err := fs.ReadFile(fsys, name)
	if err != nil {
		return fmt.Errorf("read migration %q: %w", name, err)
	}
	digest := contentaddr.Sum(body)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return &MigrationError{Name: name, Err: fmt.Errorf("begin: %w", err)}
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		return &MigrationError{Name: name, Err: err}
	}
	appliedAt := formatTime(time.Now())
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, digest, applied_at) VALUES (?, ?, ?, ?)`,
		version, name, digest, appliedAt); err != nil {
		return &MigrationError{Name: name, Err: fmt.Errorf("record version: %w", err)}
	}
	if err := tx.Commit(); err != nil {
		return &MigrationError{Name: name, Err: fmt.Errorf("commit: %w", err)}
	}
	return nil
}

func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("schema version: %w", err)
	}
	return version, nil
}
