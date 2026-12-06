package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindConformanceHost(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindLaunchHost(t, ctx, db)
	for _, statement := range []string{
		`DROP INDEX backend_conformance_by_host_backend`,
		`ALTER TABLE backend_conformance_records DROP COLUMN host_id`,
		`CREATE INDEX backend_conformance_by_backend ON backend_conformance_records (backend, id)`,
		`DELETE FROM schema_migrations WHERE name = '0152_conformance_host.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
