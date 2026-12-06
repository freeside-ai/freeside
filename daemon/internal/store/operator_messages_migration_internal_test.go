package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindOperatorMessages(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindConformanceHost(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE operator_messages`,
		`DELETE FROM schema_migrations WHERE name = '0151_operator_messages.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
