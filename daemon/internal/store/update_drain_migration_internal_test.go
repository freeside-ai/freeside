package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindUpdateDrain(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindPublishAuditWorkflows(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE update_drain_transitions`,
		`DELETE FROM schema_migrations WHERE name = '0135_update_drain.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
