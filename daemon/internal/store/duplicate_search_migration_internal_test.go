package store

import (
	"context"
	"database/sql"
	"testing"
)

func rewindDuplicateSearches(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindWorkflowPolicyRevisions(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE duplicate_searches`,
		`DELETE FROM schema_migrations WHERE name = '0137_duplicate_searches.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}
