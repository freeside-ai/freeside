package store

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestTaskDeletionMigrationKeepsIntakeOccurrences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0171_")
	seed, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	recipes := map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true}
	seedBoundIntakeOccurrence(t, ctx,
		&WriteTx{InternalTx: InternalTx{ReadTx: ReadTx{tx: seed, approvedRecipes: recipes}}, asOfRevision: 1})
	for _, statement := range []string{
		`INSERT INTO intake_occurrences
			(repository_id, issue_number, label, ordinal, repo, state, body)
		VALUES (84958515, 8, 'freeside', 1, 'owner/repo', 'present', '{"unadmitted":"present"}'),
		       (84958515, 9, 'freeside', 1, 'owner/repo', 'absent', '{"unadmitted":"absent"}'),
		       (84958515, 10, 'freeside', 1, 'owner/repo', 'closed', '{"unadmitted":"closed"}')`,
		`INSERT INTO intake_occurrences
			(repository_id, issue_number, label, ordinal, repo, state, admission_key, proposal_instance_id,
			 work_unit_id, policy_artifact_id, refusal_reason, supersession_reason, body)
		SELECT repository_id, 11, label, ordinal, repo, 'present', admission_key, proposal_instance_id,
		       work_unit_id, policy_artifact_id, 'wip_cap_exhausted', NULL, body
		FROM intake_occurrences WHERE issue_number = 7
		UNION ALL
		SELECT repository_id, 12, label, ordinal, repo, 'absent', admission_key, proposal_instance_id,
		       work_unit_id, policy_artifact_id, 'subject_input_stale', 'label_removed', body
		FROM intake_occurrences WHERE issue_number = 7
		UNION ALL
		SELECT repository_id, 13, label, ordinal, repo, 'closed', admission_key, proposal_instance_id,
		       work_unit_id, policy_artifact_id, NULL, 'issue_closed', body
		FROM intake_occurrences WHERE issue_number = 7`,
	} {
		if _, err := seed.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := seed.Commit(); err != nil {
		t.Fatal(err)
	}
	before := intakeOccurrenceRows(t, ctx, db)
	if len(before) != 7 {
		t.Fatalf("seeded %d intake occurrences, want 7", len(before))
	}

	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)
	if after := intakeOccurrenceRows(t, ctx, db); !reflect.DeepEqual(after, before) {
		t.Fatalf("intake occurrences after the rebuild = %v, want %v", after, before)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	write := &WriteTx{InternalTx: InternalTx{ReadTx: ReadTx{tx: tx, approvedRecipes: recipes}}, asOfRevision: 2}
	released, err := write.SupersedeIntakeProposal(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1,
		domain.IntakeSupersededTaskDeleted, domain.IntakeOccurrenceReleased, intakeIntTS)
	if err != nil {
		t.Fatalf("release the admitted occurrence: %v", err)
	}
	stored, err := write.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, intakeIntLabel, 1)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != domain.IntakeOccurrenceReleased || stored.Supersession == nil ||
		stored.Supersession.Reason != domain.IntakeSupersededTaskDeleted || !reflect.DeepEqual(stored, released) {
		t.Fatalf("stored occurrence = %+v, want released with a task_deleted supersession", stored)
	}
}

func intakeOccurrenceRows(t *testing.T, ctx context.Context, db *sql.DB) [][]any {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT repository_id, issue_number, label, ordinal, repo, state,
			admission_key, proposal_instance_id, work_unit_id, policy_artifact_id, refusal_reason,
			supersession_reason, body
		FROM intake_occurrences ORDER BY repository_id, issue_number, label, ordinal`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var all [][]any
	for rows.Next() {
		row := make([]any, 13)
		pointers := make([]any, len(row))
		for i := range row {
			pointers[i] = &row[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		all = append(all, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}
