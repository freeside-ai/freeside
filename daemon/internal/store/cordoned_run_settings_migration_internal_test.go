package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindCordonedRunSettings(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindExecutionHosts(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE task_writer_classes`,
		`ALTER TABLE launch_waits DROP COLUMN resource`,
		`DELETE FROM schema_migrations WHERE name = '0149_cordoned_run_settings.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
