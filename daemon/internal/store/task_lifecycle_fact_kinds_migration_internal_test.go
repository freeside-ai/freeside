package store

import (
	"context"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestTaskLifecycleFactKindsMigrationKeepsFactsAndClosures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0169_")
	const at = "2026-12-11T09:00:00Z"
	execAll(t, ctx, db,
		`INSERT INTO tasks (id, project_id, entity_version, as_of_revision, body)
		 VALUES ('task-1', 'project-1', 3, 4, '{}')`,
		`INSERT INTO runs (id, project_id, policy_digest, entity_version, as_of_revision, body, campaign_id, task_id)
		 VALUES ('run-1', 'project-1', 'sha256:policy', 1, 1, '{}', 'campaign-1', 'task-1')`,
		`INSERT INTO task_lifecycle_facts
		    (task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at)
		 VALUES ('task-1', 1, 'started', 'run-1', 'campaign-1', NULL, 'start:run-1', '`+at+`'),
		        ('task-1', 2, 'completed', 'run-1', 'campaign-1', 'workunit-run-1', 'complete:run-1', '`+at+`'),
		        ('task-1', 3, 'abandoned', 'run-1', NULL, NULL, 'abandon:start:run-1', '`+at+`')`,
		`INSERT INTO task_workflow_closures (task_id, start_ordinal, start_run_id, revision, body)
		 VALUES ('task-1', 1, 'run-1', 4, '{"closed":true}')`,
	)
	const factsSQL = `SELECT task_id, ordinal, kind, run_id, COALESCE(campaign_id, '<null>'),
		COALESCE(binding_unit_id, '<null>'), source_id, recorded_at FROM task_lifecycle_facts ORDER BY task_id, ordinal`
	const closuresSQL = `SELECT task_id, start_ordinal, start_run_id, revision, body FROM task_workflow_closures`
	factsBefore := queryRows(t, ctx, db, factsSQL)
	closuresBefore := queryRows(t, ctx, db, closuresSQL)

	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	if after := queryRows(t, ctx, db, factsSQL); strings.Join(after, "\n") != strings.Join(factsBefore, "\n") || len(after) != 3 {
		t.Fatalf("facts changed across 0169:\nbefore %q\nafter  %q", factsBefore, after)
	}
	if after := queryRows(t, ctx, db, closuresSQL); strings.Join(after, "\n") != strings.Join(closuresBefore, "\n") || len(after) != 1 {
		t.Fatalf("closures changed across 0169:\nbefore %q\nafter  %q", closuresBefore, after)
	}
	var violations int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).
		Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations = %d, %v; want 0", violations, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO task_workflow_closures (task_id, start_ordinal, start_run_id, revision, body)
		VALUES ('task-1', 9, 'run-1', 5, '{}')`); err == nil {
		t.Fatal("a closure of a missing start was accepted")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO task_lifecycle_facts
		(task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at)
		VALUES ('task-1', 4, 'operator_completed', 'run-1', 'campaign-1', NULL, 'operator-complete:start:run-1', '`+at+`')`); err != nil {
		t.Fatalf("an operator_completed fact was refused: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO task_lifecycle_facts
		 (task_id, ordinal, kind, run_id, source_id, recorded_at)
		 VALUES ('task-1', 5, '', 'run-1', 'empty-kind', '` + at + `')`,
		`INSERT INTO task_lifecycle_facts
		 (task_id, ordinal, kind, run_id, source_id, recorded_at)
		 VALUES ('task-1', 5, 'started', 'run-1', 'start:run-1', '` + at + `')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err == nil {
			t.Fatalf("accepted %s", statement)
		}
	}
}
