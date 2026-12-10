package store

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestExecutionModeMigrationRewritesStoredWriterClasses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0162_")
	const at = "2026-01-02T03:04:05Z"
	oldRevision := func(project string, revision int, value string) string {
		number := strconv.Itoa(revision)
		return `INSERT INTO project_settings_revisions (project_id, revision, section, set_by, set_at, body)
		 VALUES ('` + project + `', ` + number + `, 'writer_class', 'cli:operator', '` + at + `',
		 '{"project_id":"` + project + `","revision":` + number +
			`,"section":"writer_class","value":` + value + `,"set_by":"cli:operator","set_at":"` + at + `"}')`
	}
	execAll(t, ctx, db,
		oldRevision("warded", 1, `"fresh_vm_read_only_volume_handoff"`),
		oldRevision("cordoned", 1, `"cordoned_host_process"`),
		oldRevision("cleared", 1, `"fresh_vm_read_only_volume_handoff"`),
		oldRevision("cleared", 2, `null`),
		`INSERT INTO project_settings_revisions (project_id, revision, section, set_by, set_at, body)
		 VALUES ('warded', 2, 'hand_back_label', 'cli:operator', '`+at+`',
		 '{"project_id":"warded","revision":2,"section":"hand_back_label","value":"needs-rework","set_by":"cli:operator","set_at":"`+at+`"}')`,
		`INSERT INTO tasks (id, project_id, entity_version, as_of_revision, body) VALUES ('task-1', 'warded', 1, 1, '{}')`,
		`INSERT INTO task_writer_classes (task_id, class, set_by, set_at)
		 VALUES ('task-1', 'fresh_vm_read_only_volume_handoff', 'cli:operator', '`+at+`')`,
	)
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	read := &ReadTx{tx: tx}
	ward, cordoned := domain.ExecutionModeWard, domain.ExecutionModeCordoned
	for project, want := range map[domain.ProjectID]*domain.ExecutionMode{
		"warded": &ward, "cordoned": &cordoned, "cleared": nil,
	} {
		revisions, err := read.ProjectSettingsRevisions(ctx, project)
		if err != nil {
			t.Fatalf("project %s revisions: %v", project, err)
		}
		for _, revision := range revisions {
			var stored string
			if err := tx.QueryRowContext(ctx,
				`SELECT body FROM project_settings_revisions WHERE project_id = ? AND revision = ?`,
				project, revision.Revision).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if encoded, err := encode(revision); err != nil || encoded != stored {
				t.Fatalf("project %s revision %d re-encodes to %s, %v; stored %s",
					project, revision.Revision, encoded, err, stored)
			}
		}
		record, err := domain.NewProjectSettingsRecord(project, revisions)
		if err != nil {
			t.Fatalf("project %s record: %v", project, err)
		}
		got := map[domain.ProjectSettingsSection]string{}
		for _, section := range record.Sections {
			got[section.Section] = string(section.Value)
		}
		if _, old := got["writer_class"]; old {
			t.Fatalf("project %s still holds a writer_class section", project)
		}
		value, held := got[domain.ProjectSectionExecutionMode]
		switch {
		case want == nil && held:
			t.Fatalf("project %s holds execution_mode %s, want it cleared", project, value)
		case want != nil && value != `"`+string(*want)+`"`:
			t.Fatalf("project %s holds execution_mode %q, want %q", project, value, *want)
		}
	}
	var label string
	if err := tx.QueryRowContext(ctx,
		`SELECT body FROM project_settings_revisions WHERE project_id = 'warded' AND revision = 2`,
	).Scan(&label); err != nil {
		t.Fatal(err)
	}
	if label != `{"project_id":"warded","revision":2,"section":"hand_back_label","value":"needs-rework",`+
		`"set_by":"cli:operator","set_at":"`+at+`"}` {
		t.Fatalf("another section's revision changed: %s", label)
	}

	setting, err := read.TaskExecutionMode(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	wantAt, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	if setting == nil || *setting != (domain.TaskExecutionMode{
		TaskID: "task-1", Mode: domain.ExecutionModeWard, SetBy: "cli:operator", SetAt: wantAt,
	}) {
		t.Fatalf("migrated task setting = %+v, want ward set by cli:operator at %s", setting, at)
	}
	if exists, err := read.tableExists(ctx, "task_writer_classes"); err != nil || exists {
		t.Fatalf("task_writer_classes exists = %v, %v; want it dropped", exists, err)
	}
}
