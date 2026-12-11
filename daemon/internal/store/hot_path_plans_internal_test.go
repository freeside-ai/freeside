package store

import (
	"strings"
	"testing"
)

func TestHotPathQueryPlans(t *testing.T) {
	t.Parallel()
	st := openTemplateStore(t, Options{})
	cases := []struct {
		name        string
		sql         string
		args        []any
		table       string
		index       string
		forbidBTree bool
	}{
		{
			name:        "outbox_by_status",
			sql:         listOutboxByStatusSQL,
			args:        []any{"kind", "pending"},
			table:       "outbox",
			index:       "outbox_by_kind_status",
			forbidBTree: true,
		},
		{
			name:  "outbox_pending",
			sql:   listPendingOutboxSQL,
			args:  []any{"kind", "pending", "dispatching"},
			table: "outbox",
			index: "outbox_by_kind_status",
		},
		{
			name:  "commands_by_item",
			sql:   `SELECT command_id FROM commands WHERE item_id = ? ORDER BY command_id`,
			args:  []any{"item-1"},
			table: "commands",
			index: "commands_by_item",
		},
		{
			name: "commands_by_action",
			sql: `SELECT command_id FROM commands
WHERE action IN (SELECT value FROM json_each(?))
ORDER BY command_id`,
			args:  []any{`["approve"]`},
			table: "commands",
			index: "commands_by_action",
		},
		{
			name: "effect_proposal_instances_eq",
			sql: `SELECT instance_id FROM effect_proposal_instances
WHERE subject_handle = ? AND effect_kind = ? ORDER BY instance_id`,
			args:  []any{"handle-1", "source_issue_closure"},
			table: "effect_proposal_instances",
			index: "effect_proposal_instances_by_subject",
		},
		{
			name: "effect_proposal_instances_in",
			sql: `SELECT instance_id, effect_kind FROM effect_proposal_instances
WHERE subject_handle = ? AND effect_kind IN (?, ?)
ORDER BY instance_id`,
			args:  []any{"handle-1", "follow_up_filing", "issue_comment"},
			table: "effect_proposal_instances",
			index: "effect_proposal_instances_by_subject",
		},
		{
			name:  "review_admissions_by_run",
			sql:   `SELECT invocation_id FROM review_admissions WHERE run_id = ?`,
			args:  []any{"run-1"},
			table: "review_admissions",
			index: "review_admissions_by_run",
		},
		{
			name:  "findings_by_run",
			sql:   `SELECT id, body FROM findings WHERE run_id = ? ORDER BY id`,
			args:  []any{"run-1"},
			table: "findings",
			index: "findings_by_run",
		},
		{
			name:  "runs_by_project",
			sql:   `SELECT id FROM runs WHERE project_id = ? ORDER BY id`,
			args:  []any{"project-1"},
			table: "runs",
			index: "runs_by_project",
		},
		{
			name: "attention_items_open_by_task",
			sql: `SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items WHERE subject_task_id = ? AND status = 'open' ORDER BY id`,
			args:  []any{"task-1"},
			table: "attention_items",
			index: "attention_items_by_task",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := st.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tc.sql, tc.args...)
			if err != nil {
				t.Fatalf("explain: %v", err)
			}
			var details []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					_ = rows.Close()
					t.Fatalf("scan: %v", err)
				}
				details = append(details, detail)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				t.Fatalf("rows: %v", err)
			}
			if err := rows.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			plan := strings.Join(details, " | ")
			t.Logf("%s => %s", tc.name, plan)

			wantIndex := "USING INDEX " + tc.index
			wantCovering := "USING COVERING INDEX " + tc.index
			if !strings.Contains(plan, wantIndex) && !strings.Contains(plan, wantCovering) {
				t.Fatalf("plan %q does not use index %s", plan, tc.index)
			}
			if strings.Contains(plan, "SCAN "+tc.table) {
				t.Fatalf("plan %q scans table %s", plan, tc.table)
			}
			if tc.forbidBTree && strings.Contains(plan, "USE TEMP B-TREE") {
				t.Fatalf("plan %q uses a temp B-tree", plan)
			}
		})
	}
}
