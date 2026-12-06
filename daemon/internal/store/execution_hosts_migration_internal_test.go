package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindExecutionHosts(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindOperatorMessages(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE execution_host_conditions`,
		`DROP TABLE execution_hosts`,
		`DELETE FROM schema_migrations WHERE name = '0150_execution_hosts.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
