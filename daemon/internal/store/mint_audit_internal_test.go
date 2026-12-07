package store

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func rewindPublishAuditWorkflows(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindDuplicateSearches(t, ctx, db)
	for _, statement := range []string{
		`ALTER TABLE publish_mint_audits DROP COLUMN requested_workflows`,
		`ALTER TABLE publish_mint_audits DROP COLUMN granted_workflows`,
		`DELETE FROM schema_migrations WHERE name = '0136_publish_audit_workflows.sql'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestEncryptedRestoreRoundTripsMintAuditIssues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	record := func(repo, requested, granted string) {
		t.Helper()
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.RecordMintAudit(ctx, MintAudit{
				MintedAt:       time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC),
				RegistrationID: 4365457, InstallationID: 424242, RepositoryID: 990011,
				Repo:              repo,
				RequestedMetadata: "read", GrantedMetadata: "read",
				RequestedIssues: requested, GrantedIssues: granted,
				RequestedWorkflows: granted, GrantedWorkflows: requested,
				ExpiresAt: time.Date(2026, 7, 17, 13, 0, 0, 0, time.UTC),
			})
			return err
		}); err != nil {
			t.Fatalf("record %s: %v", repo, err)
		}
	}
	record("freeside-ai/checkpointed-repo", "write", "read")

	plaintext, err := serializeStoreCheckpoint(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	sourceDB, source, err := openDeserializedBackupDatabase(ctx, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDeserializedBackupDatabase(sourceDB, source)
	record("freeside-ai/post-checkpoint-repo", "", "")

	if _, err := s.restoreFromDatabase(ctx, source); err != nil {
		t.Fatalf("restore: %v", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT repo, requested_issues, granted_issues, requested_workflows, granted_workflows FROM publish_mint_audits`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got [][5]string
	for rows.Next() {
		var row [5]string
		if err := rows.Scan(&row[0], &row[1], &row[2], &row[3], &row[4]); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := [5]string{"freeside-ai/checkpointed-repo", "write", "read", "read", "write"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("restored audits = %q, want only %q", got, want)
	}
}
