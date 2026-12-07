package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindDeviceNotificationPreferences(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindAttentionItemViews(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE device_notification_preferences`,
		`DELETE FROM schema_migrations WHERE name = '0131_device_notification_preferences.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
