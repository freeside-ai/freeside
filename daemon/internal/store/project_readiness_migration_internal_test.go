package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindProjectReadiness(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindSupersededExecutionAdmissions(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE project_readiness`,
		`DELETE FROM schema_migrations WHERE name = '0146_project_readiness.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
