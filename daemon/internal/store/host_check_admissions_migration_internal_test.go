package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestHostCheckMigrationKeepsCordonedCheckAdmissions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openRawThrough(t, "0173_")
	const digest = "sha256:cd00000000000000000000000000000000000000000000000000000000000000"
	execAll(t, ctx, db,
		`INSERT INTO tasks (id, project_id, entity_version, as_of_revision, body) VALUES ('task-1', 'project', 1, 1, '{}')`,
		`INSERT INTO runs (id, project_id, task_id, policy_digest, entity_version, as_of_revision, body)
		 VALUES ('run-1', 'project', 'task-1', 'sha256:p', 1, 1, '{}')`,
		`INSERT INTO cordoned_check_admissions
			(invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
			 operating_mode, commands, places, admitted_at, ended_at)
		 VALUES ('verify-z', 'run-1', 'cordoned_host_process', 'mini', '`+digest+`',
		         'unattended', 3, 2, '2026-12-01T01:00:00Z', NULL),
		        ('verify-a', 'run-1', 'uncordoned_simulator_host_process', 'attic', '`+digest+`',
		         'attended_dev', 1, 1, '2026-12-01T02:00:00Z', NULL),
		        ('verify-m', 'run-1', 'cordoned_host_process', 'daemon', '`+digest+`',
		         'attended_dev', 2, 1, '2026-12-01T00:00:00Z', '2026-12-01T00:05:00Z')`,
	)
	if err := migrate(ctx, db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, db)
	execAll(t, ctx, db, `INSERT INTO cordoned_check_admissions
			(invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
			 operating_mode, commands, places, admitted_at, ended_at)
		 VALUES ('host-check', NULL, 'cordoned_host_process', 'mini', '`+digest+`',
		         'unattended', 2, 1, '2026-12-01T03:00:00Z', NULL)`)

	at := func(clock string) time.Time {
		parsed, err := time.Parse(time.RFC3339, "2026-12-01T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	ended := at("00:05:00")
	open := []domain.CordonedCheckAdmission{
		{
			InvocationID: "verify-z", RunID: "run-1",
			IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: "mini",
			BackendConfigurationDigest: digest, OperatingMode: domain.ModeUnattended,
			Commands: 3, Places: 2, AdmittedAt: at("01:00:00"),
		},
		{
			InvocationID: "verify-a", RunID: "run-1",
			IsolationClass: domain.BackendUncordonedSimulatorHostProcess, ExecutionHostID: "attic",
			BackendConfigurationDigest: digest, OperatingMode: domain.ModeAttendedDev,
			Commands: 1, Places: 1, AdmittedAt: at("02:00:00"),
		},
		{
			InvocationID:   "host-check",
			IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: "mini",
			BackendConfigurationDigest: digest, OperatingMode: domain.ModeUnattended,
			Commands: 2, Places: 1, AdmittedAt: at("03:00:00"),
		},
	}
	closed := domain.CordonedCheckAdmission{
		InvocationID: "verify-m", RunID: "run-1",
		IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID,
		BackendConfigurationDigest: digest, OperatingMode: domain.ModeAttendedDev,
		Commands: 2, Places: 1, AdmittedAt: at("00:00:00"), EndedAt: &ended,
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	read := &ReadTx{tx: tx}
	if got, err := read.ListOpenCordonedChecks(ctx); err != nil || !reflect.DeepEqual(got, open) {
		t.Fatalf("open admissions after the rebuild = %+v, %v; want %+v", got, err, open)
	}
	if got, found, err := read.CordonedCheckAdmission(ctx, closed.InvocationID); err != nil || !found ||
		!reflect.DeepEqual(got, closed) {
		t.Fatalf("ended admission after the rebuild = %+v, %t, %v; want %+v", got, found, err, closed)
	}
	var indexes int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema
		WHERE type = 'index' AND name = 'cordoned_check_admissions_open'
		  AND tbl_name = 'cordoned_check_admissions'`).Scan(&indexes); err != nil || indexes != 1 {
		t.Fatalf("open-admission indexes after the rebuild = %d, %v; want 1", indexes, err)
	}
}
