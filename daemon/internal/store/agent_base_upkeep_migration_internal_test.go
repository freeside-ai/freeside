package store

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func rewindAdmittedAgentBases(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindAgentBaseBumpSchedule(t, ctx, db)
	execAll(t, ctx, db,
		`DROP TABLE admitted_agent_base_pointers`,
		`DROP TABLE admitted_agent_bases`,
		`DELETE FROM schema_migrations WHERE name = '0154_admitted_agent_bases.sql'`,
	)
}

func rewindAgentBaseBumpSchedule(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindHostBoundSignIns(t, ctx, db)
	execAll(t, ctx, db,
		`DELETE FROM schema_migrations WHERE name = '0175_usage_pool_unlimited_launches.sql'`,
		`ALTER TABLE usage_pools ADD COLUMN max_parallel_executions INTEGER NOT NULL CHECK (max_parallel_executions >= 1)`,
		`CREATE TABLE candidate_authorizations_rewound (
		    id                   TEXT NOT NULL PRIMARY KEY CHECK (id <> ''),
		    repo                 TEXT NOT NULL CHECK (repo <> ''),
		    base_sha             TEXT NOT NULL CHECK (base_sha <> ''),
		    head_sha             TEXT NOT NULL CHECK (head_sha <> ''),
		    trust_profile_digest TEXT NOT NULL CHECK (trust_profile_digest <> ''),
		    created_at           TEXT NOT NULL CHECK (created_at <> ''),
		    body                 TEXT NOT NULL,
		    UNIQUE (repo, head_sha, trust_profile_digest),
		    FOREIGN KEY (repo, trust_profile_digest) REFERENCES trust_profiles(repo, profile_digest)
		) STRICT`,
		`INSERT INTO candidate_authorizations_rewound
		    (rowid, id, repo, base_sha, head_sha, trust_profile_digest, created_at, body)
		 SELECT rowid, id, repo, base_sha, head_sha, trust_profile_digest, created_at, body
		 FROM candidate_authorizations`,
		`DROP TABLE candidate_authorizations`,
		`ALTER TABLE candidate_authorizations_rewound RENAME TO candidate_authorizations`,
		`DELETE FROM schema_migrations WHERE name = '0174_candidate_authorization_attempts.sql'`,
		`DROP TABLE task_deletions`,
		`DROP TABLE task_delete_commands`,
		`CREATE TABLE intake_occurrences_rewound (
		    repository_id        INTEGER NOT NULL CHECK (repository_id > 0),
		    issue_number         INTEGER NOT NULL CHECK (issue_number > 0),
		    label                TEXT NOT NULL CHECK (label <> ''),
		    ordinal              INTEGER NOT NULL CHECK (ordinal >= 1),
		    repo                 TEXT NOT NULL CHECK (repo <> ''),
		    state                TEXT NOT NULL CHECK (state IN ('present', 'absent', 'closed')),
		    admission_key        TEXT REFERENCES effect_proposal_instances (admission_key),
		    proposal_instance_id TEXT REFERENCES effect_proposal_instances (instance_id),
		    work_unit_id         TEXT REFERENCES work_unit_declarations (unit_id),
		    policy_artifact_id   TEXT,
		    refusal_reason       TEXT CHECK (
		        refusal_reason IS NULL
		        OR refusal_reason IN ('wip_cap_exhausted', 'mode_not_authorized',
		                              'subject_input_missing', 'subject_input_stale')
		    ),
		    supersession_reason  TEXT CHECK (
		        supersession_reason IS NULL
		        OR supersession_reason IN ('label_removed', 'issue_closed')
		    ),
		    body                 TEXT NOT NULL CHECK (body <> ''),
		    PRIMARY KEY (repository_id, issue_number, label, ordinal),
		    CHECK (
		        (admission_key IS NULL AND proposal_instance_id IS NULL
		            AND work_unit_id IS NULL AND policy_artifact_id IS NULL)
		        OR (admission_key IS NOT NULL AND proposal_instance_id IS NOT NULL
		            AND work_unit_id IS NOT NULL AND policy_artifact_id IS NOT NULL)
		    ),
		    CHECK (refusal_reason IS NULL OR admission_key IS NOT NULL),
		    CHECK (supersession_reason IS NULL OR admission_key IS NOT NULL)
		) STRICT`,
		`INSERT INTO intake_occurrences_rewound SELECT * FROM intake_occurrences`,
		`DROP TABLE intake_occurrences`,
		`ALTER TABLE intake_occurrences_rewound RENAME TO intake_occurrences`,
		`DELETE FROM schema_migrations WHERE name = '0171_task_deletion.sql'`,
		`DELETE FROM schema_migrations WHERE name = '0173_host_check_admissions.sql'`,
		`ALTER TABLE cordoned_check_admissions DROP COLUMN places`,
		`DELETE FROM schema_migrations WHERE name = '0172_cordoned_check_places.sql'`,
		`DROP TABLE task_complete_commands`,
		`DELETE FROM schema_migrations WHERE name = '0170_task_complete_commands.sql'`,
		`DELETE FROM schema_migrations WHERE name = '0169_task_lifecycle_fact_kinds.sql'`,
		`DROP TABLE default_branch_recipes`,
		`DELETE FROM schema_migrations WHERE name = '0168_default_branch_recipes.sql'`,
		`DROP INDEX attention_items_by_task`,
		`DROP INDEX runs_by_project`,
		`DROP INDEX findings_by_run`,
		`DROP INDEX review_admissions_by_run`,
		`DROP INDEX effect_proposal_instances_by_subject`,
		`DROP INDEX commands_by_action`,
		`DROP INDEX commands_by_item`,
		`DROP INDEX outbox_by_kind_status`,
		`DELETE FROM schema_migrations WHERE name = '0167_hot_path_indexes.sql'`,
		`DROP TABLE project_cordoned_modes`,
		`DELETE FROM schema_migrations WHERE name = '0166_project_cordoned_modes.sql'`,
		`DELETE FROM schema_migrations WHERE name = '0165_device_scope.sql'`,
		`ALTER TABLE review_admissions DROP COLUMN execution_host_id`,
		`ALTER TABLE review_admissions DROP COLUMN runner_class`,
		`DELETE FROM schema_migrations WHERE name = '0164_review_admission_class.sql'`,
		`DROP INDEX adapter_conformance_by_proof`,
		`ALTER TABLE adapter_conformance_records DROP COLUMN launch_stage`,
		`ALTER TABLE adapter_conformance_records DROP COLUMN runner_class`,
		`DELETE FROM schema_migrations WHERE name = '0163_adapter_conformance_class.sql'`,
		`DROP TABLE task_execution_modes`,
		`CREATE TABLE task_writer_classes (
		    task_id TEXT NOT NULL PRIMARY KEY REFERENCES tasks (id),
		    class   TEXT NOT NULL CHECK (class <> ''),
		    set_by  TEXT NOT NULL CHECK (set_by <> ''),
		    set_at  TEXT NOT NULL CHECK (set_at <> '')
		) STRICT`,
		`DELETE FROM schema_migrations WHERE name = '0162_execution_mode.sql'`,
		`DROP TABLE antigravity_call_approval_kinds`,
		`DROP TABLE antigravity_call_approvals`,
		`DELETE FROM schema_migrations WHERE name = '0161_antigravity_call_approvals.sql'`,
		`DELETE FROM schema_migrations WHERE name = '0160_enrollment_generation_optional_digest.sql'`,
		`DROP TABLE enrolled_hosts`,
		`DROP TABLE control_plane`,
		`DELETE FROM schema_migrations WHERE name = '0159_control_plane.sql'`,
		`DROP TABLE task_slot_verifications`,
		`DELETE FROM schema_migrations WHERE name = '0158_task_slot_verifications.sql'`,
		`DROP TABLE follow_up_filing_policy_approvals`,
		`DELETE FROM schema_migrations WHERE name = '0157_follow_up_filing_policy_approvals.sql'`,
	)
	rewindCordonedChecks(t, ctx, db)
	execAll(t, ctx, db,
		`CREATE TABLE schedules_0154 (
		    id             TEXT NOT NULL PRIMARY KEY CHECK (id <> ''),
		    project_id     TEXT NOT NULL CHECK (project_id <> ''),
		    kind           TEXT NOT NULL CHECK (kind IN (
		                       'pr_checks_deadline', 'review_wait_threshold',
		                       'base_advance_watch', 'installation_poll',
		                       'doctor', 'janitor', 'image_upkeep')),
		    status         TEXT NOT NULL CHECK (status IN (
		                       'armed', 'fired', 'resolved', 'expired')),
		    generation     INTEGER NOT NULL CHECK (generation >= 1),
		    run_id         TEXT REFERENCES runs(id),
		    policy_digest  TEXT CHECK (policy_digest IS NULL OR policy_digest <> ''),
		    fire_at        INTEGER,
		    entity_version INTEGER NOT NULL,
		    as_of_revision INTEGER NOT NULL,
		    body           TEXT NOT NULL,
		    CHECK (
		        (kind IN ('pr_checks_deadline', 'review_wait_threshold', 'base_advance_watch'))
		        = (run_id IS NOT NULL AND policy_digest IS NOT NULL)
		    )
		) STRICT`,
		`INSERT INTO schedules_0154 SELECT * FROM schedules`,
		`DROP TABLE schedules`,
		`ALTER TABLE schedules_0154 RENAME TO schedules`,
		`CREATE INDEX schedules_due ON schedules (status, fire_at)`,
		`DELETE FROM schema_migrations WHERE name = '0155_agent_base_bump_schedule.sql'`,
	)
}

func execAll(t *testing.T, ctx context.Context, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestAgentBaseBumpScheduleMigrationKeepsSchedules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRawThrough(t, "0155_")
	created := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	interval := int64(3600)
	schedule := func(id domain.ScheduleID, kind domain.ScheduleKind) domain.Schedule {
		s, err := domain.NewSchedule(domain.ScheduleInput{
			ID: id, ProjectID: "project-system", Kind: kind,
			Subject:   domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
			CreatedAt: created, IntervalSeconds: &interval,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	write := func(fn func(*WriteTx) error) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fn(&WriteTx{InternalTx: InternalTx{ReadTx: ReadTx{tx: tx}}, asOfRevision: 1}); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	armed := []domain.Schedule{
		schedule("schedule-doctor", domain.ScheduleDoctor),
		schedule("schedule-image-upkeep", domain.ScheduleImageUpkeep),
	}
	write(func(tx *WriteTx) error {
		for _, s := range armed {
			if err := tx.PutSchedule(ctx, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)

	bump := schedule("schedule-agent-base-bump", domain.ScheduleAgentBaseBump)
	write(func(tx *WriteTx) error {
		for _, s := range armed {
			got, err := tx.GetSchedule(ctx, s.ID)
			if err != nil {
				return err
			}
			if got.Kind != s.Kind || got.Generation != s.Generation || got.Status != s.Status {
				t.Errorf("kept schedule %s = %+v, want %+v", s.ID, got, s)
			}
		}
		return tx.PutSchedule(ctx, bump)
	})
}
