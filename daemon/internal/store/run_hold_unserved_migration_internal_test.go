package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindRunHoldUnservedDetail(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindUpdateDrain(t, ctx, db)
	for _, statement := range []string{
		`ALTER TABLE run_hold_observations DROP COLUMN detail_unserved_part`,
		`ALTER TABLE run_hold_observations DROP COLUMN detail_unserved_enrollment`,
		`DELETE FROM schema_migrations WHERE name = '0134_run_hold_unserved_detail.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
