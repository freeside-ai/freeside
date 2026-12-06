package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindLaunchHost(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindAdmittedAgentBases(t, ctx, db)
	for _, statement := range []string{
		`ALTER TABLE execution_admissions DROP COLUMN execution_host_id`,
		`ALTER TABLE run_hold_observations DROP COLUMN cordoned_launch`,
		`DELETE FROM schema_migrations WHERE name = '0153_launch_host.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
