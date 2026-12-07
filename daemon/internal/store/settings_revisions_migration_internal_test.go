package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindSettingsRevisions(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindUsagePoolCallLimit(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE instance_settings_revisions`,
		`DROP TABLE project_settings_revisions`,
		`DELETE FROM schema_migrations WHERE name = '0142_settings_revisions.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
