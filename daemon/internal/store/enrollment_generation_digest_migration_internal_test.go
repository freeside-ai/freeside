package store

import (
	"context"
	"database/sql"
	"testing"

	"github.com/freeside-ai/freeside/daemon/migrations"
)

// TestEnrollmentGenerationDigestMigrationKeepsRows: a generation and its
// integrity mark recorded at 0159 survive 0160's rebuild unchanged, the
// mark's reference to the generation still holds, and the rebuilt column
// then takes NULL but still refuses an empty digest.
func TestEnrollmentGenerationDigestMigrationKeepsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0160_")
	const (
		digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		expiry = "2026-01-03T03:04:05Z"
		at     = "2026-01-02T03:04:05Z"
	)
	for _, statement := range []string{
		`INSERT INTO auth_identities
		    (id, provider, auth_store_mutation_lease, refresh_strategy,
		     supports_read_only_auth_snapshot, recorded_at, body, account_binding)
		 VALUES ('auth-1', 'openai', 1, 'on_demand', 1, '` + at + `', '{}', 'acct-1')`,
		`INSERT INTO client_enrollments
		    (id, auth_identity_id, harness_client, route, auth_method, credential_mode,
		     refresh_strategy, supports_read_only_auth_snapshot, account_binding, recorded_at, body)
		 VALUES ('enroll-1', 'auth-1', 'codex_cli', 'openai_chatgpt_codex', 'oauth',
		         'subscription_contained', 'on_demand', 1, 'acct-1', '` + at + `', '{}')`,
		`INSERT INTO client_enrollment_generations
		    (enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
		     account_binding, token_expiry, recorded_at, body)
		 VALUES ('enroll-1', 1, 'codex-store', '` + digest + `', 3, 'acct-1',
		         '` + expiry + `', '` + at + `', '{"ordinal":1}'),
		        ('enroll-1', 2, 'codex-store', '` + digest + `', 4, 'acct-1',
		         NULL, '` + at + `', '{"ordinal":2}')`,
		`INSERT INTO generation_integrity_marks
		    (enrollment_id, ordinal, finding, observed_at, body)
		 VALUES ('enroll-1', 1, 'truncation', '` + at + `', '{}')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	type row struct {
		ordinal    int
		volume     string
		digest     sql.NullString
		fence      int64
		account    string
		expiry     sql.NullString
		recordedAt string
		body       string
	}
	want := []row{
		{
			1, "codex-store",
			sql.NullString{String: digest, Valid: true},
			3, "acct-1",
			sql.NullString{String: expiry, Valid: true},
			at, `{"ordinal":1}`,
		},
		{
			2, "codex-store",
			sql.NullString{String: digest, Valid: true},
			4, "acct-1",
			sql.NullString{},
			at, `{"ordinal":2}`,
		},
	}
	rows, err := db.QueryContext(ctx, `SELECT ordinal, auth_store_volume, store_manifest_digest,
		lease_fence, account_binding, token_expiry, recorded_at, body
		FROM client_enrollment_generations WHERE enrollment_id = 'enroll-1' ORDER BY ordinal`)
	if err != nil {
		t.Fatal(err)
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.ordinal, &r.volume, &r.digest, &r.fence, &r.account,
			&r.expiry, &r.recordedAt, &r.body); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("kept generations = %+v, want %+v", got, want)
	}

	var marks int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM generation_integrity_marks
		WHERE enrollment_id = 'enroll-1' AND ordinal = 1`).Scan(&marks); err != nil || marks != 1 {
		t.Fatalf("integrity marks = %d, %v; want 1", marks, err)
	}
	var violations int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).
		Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations = %d, %v; want 0", violations, err)
	}
	// The mark's reference still binds: a mark naming no generation refuses.
	if _, err := db.ExecContext(ctx, `INSERT INTO generation_integrity_marks
		(enrollment_id, ordinal, finding, observed_at, body)
		VALUES ('enroll-1', 9, 'truncation', '`+at+`', '{}')`); err == nil {
		t.Fatal("a mark on a missing generation was accepted")
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO client_enrollment_generations
		(enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
		 account_binding, token_expiry, recorded_at, body)
		VALUES ('enroll-1', 3, 'codex-store', NULL, 5, 'acct-1', NULL, '`+at+`', '{}')`); err != nil {
		t.Fatalf("a NULL digest was refused: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO client_enrollment_generations
		(enrollment_id, ordinal, auth_store_volume, store_manifest_digest, lease_fence,
		 account_binding, token_expiry, recorded_at, body)
		VALUES ('enroll-1', 4, 'codex-store', '', 6, 'acct-1', NULL, '`+at+`', '{}')`); err == nil {
		t.Fatal("an empty digest was accepted")
	}
}
