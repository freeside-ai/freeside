package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func rewindWorkflowPolicyRevisions(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindIssueCommentLedger(t, ctx, db)
	for _, statement := range []string{
		`DROP TABLE workflow_policy_revisions`,
		`DELETE FROM schema_migrations WHERE name = '0138_workflow_policy_revisions.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestWorkflowPolicyRevisionsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.db")
	copySnapshotThrough(t, path, "0138_")
	st := openTemplateStoreAt(t, path, Options{})
	assertAtHead(t, st.db)
	if err := st.Read(ctx, func(tx *ReadTx) error {
		layers, err := tx.WorkflowPolicyLayers(ctx)
		if err == nil && layers.Revision() != 0 {
			t.Errorf("workflow policy revision after 0138 = %d, want 0", layers.Revision())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
