package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindLaunchWaitKeepalive(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindRunHoldUnservedDetail(t, ctx, db)
	for _, statement := range []string{
		`ALTER TABLE launch_waits DROP COLUMN kept_at`,
		`DELETE FROM schema_migrations WHERE name = '0133_launch_wait_keepalive.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
}
