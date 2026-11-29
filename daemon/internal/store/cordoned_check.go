package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// Cordoned check admissions and verification commands (migration 0156,
// issue #3627). A verification that runs its recipe as check launches is
// admitted once, before any command runs, and the admission holds one place
// in its host's cordoned count, beside the cordoned writers there, until the
// engine records that every check it ran has a proven end. The rows are
// daemon-internal.

const (
	selectCordonedCheckSQL = `
SELECT invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
       operating_mode, commands, admitted_at, ended_at
FROM cordoned_check_admissions`
	putCordonedCheckSQL = `
INSERT INTO cordoned_check_admissions
    (invocation_id, run_id, isolation_class, execution_host_id, backend_configuration_digest,
     operating_mode, commands, admitted_at, ended_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, NULL)
ON CONFLICT (invocation_id) DO UPDATE SET
    run_id = excluded.run_id, isolation_class = excluded.isolation_class,
    execution_host_id = excluded.execution_host_id,
    backend_configuration_digest = excluded.backend_configuration_digest,
    operating_mode = excluded.operating_mode, commands = excluded.commands,
    admitted_at = excluded.admitted_at, ended_at = NULL`
	endCordonedCheckSQL = `
UPDATE cordoned_check_admissions SET ended_at = ?2 WHERE invocation_id = ?1 AND ended_at IS NULL`
	putVerificationCommandSQL = `
INSERT INTO verification_commands (invocation_id, ordinal, run_id, room, isolation_class, execution_host_id)
VALUES (?1, ?2, ?3, ?4, ?5, ?6)
ON CONFLICT (invocation_id, ordinal) DO NOTHING`
	listRunVerificationCommandsSQL = `
SELECT invocation_id, ordinal, run_id, room, isolation_class, execution_host_id
FROM verification_commands WHERE run_id = ? ORDER BY rowid`
)

// AdmitCordonedCheck admits a verification's checks on the host admission
// names, or returns the admission that already holds the verification's
// place. Tier A: it is where a check is granted the cordoned class. What
// it re-checks, in the admitting transaction:
//
//   - the record validates, names no end, and is the cordoned class;
//   - under unattended operation, the host's current durable proof of the
//     cordoned class passes for the admission's configuration digest and
//     covers capabilities, the backend's live declaration (the mint gate a
//     writer's admission passes);
//   - for a new admission, or one whose earlier place has ended, the host is
//     open, under no memory pressure, and has room in its cordoned count, and
//     no older cordoned launch waits ahead, or it returns
//     *domain.CordonedLaunchCapError.
//
// An open admission for the verification is the restart case: it keeps its
// place and its recorded host whatever the count and the memory pressure are
// now, as a writer's held place does, and the stored record is returned in
// place of admission. An ended one is reopened under the new admission's fields. A grant ends the
// verification's cordoned_launch wait.
func (tx *WriteTx) AdmitCordonedCheck(
	ctx context.Context, admission domain.CordonedCheckAdmission, capabilities domain.CapabilitySnapshot,
) (domain.CordonedCheckAdmission, error) {
	if err := admission.Validate(); err != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admit cordoned check: %w", err)
	}
	if admission.EndedAt != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admit cordoned check %q with an end: %w",
			admission.InvocationID, domain.ErrInvalidCordonedCheck)
	}
	stored, found, err := tx.CordonedCheckAdmission(ctx, admission.InvocationID)
	if err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	if found && stored.RunID != admission.RunID {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("cordoned check %q is run %q's, not %q: %w",
			admission.InvocationID, stored.RunID, admission.RunID, domain.ErrParentKeyMismatch)
	}
	held := found && stored.EndedAt == nil
	if held {
		admission = stored
	}
	if err := tx.requireCordonedCheckConformant(ctx, admission, capabilities); err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	if held {
		return stored, nil
	}
	if err := tx.requireCheckPlace(ctx, admission); err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, admission.InvocationID); err != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("end cordoned check %q wait: %w", admission.InvocationID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, putCordonedCheckSQL,
		admission.InvocationID, admission.RunID, admission.IsolationClass, admission.ExecutionHostID,
		admission.BackendConfigurationDigest, admission.OperatingMode, admission.Commands,
		formatTime(admission.AdmittedAt),
	); err != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admit cordoned check %q: %w", admission.InvocationID, err)
	}
	return admission, nil
}

// requireCheckPlace is the cordoned count's and the pressure hold's gate on a
// new check admission: the rule placeAdmission applies to a writer offered one
// host. The fact names every host in id order: the admission's host with what closes it,
// and each other host as unreachable, since no check is offered there.
func (tx *WriteTx) requireCheckPlace(ctx context.Context, admission domain.CordonedCheckAdmission) error {
	running, err := tx.runningCordonedLaunches(ctx)
	if err != nil {
		return fmt.Errorf("place cordoned check %q: %w", admission.InvocationID, err)
	}
	count := 0
	holders := make([]domain.InvocationID, 0, len(running))
	for _, launch := range running {
		if launch.invocation == admission.InvocationID {
			continue
		}
		holders = append(holders, launch.invocation)
		if launch.host == admission.ExecutionHostID {
			count++
		}
	}
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return fmt.Errorf("place cordoned check %q: %w", admission.InvocationID, err)
	}
	var (
		considered = make([]domain.CordonedLaunchHost, 0, len(hosts))
		open, seen bool
	)
	for _, host := range hosts {
		closed := make(map[domain.ExecutionHostCondition]bool)
		for _, observed := range host.Conditions {
			if observed.Condition.ClosesEveryLaunch() {
				closed[observed.Condition] = true
			}
		}
		entry := domain.CordonedLaunchHost{HostID: host.ID, Conditions: []domain.ExecutionHostCondition{}}
		if host.ID != admission.ExecutionHostID {
			if len(closed) == 0 {
				closed[domain.ExecutionHostUnreachable] = true
			}
		} else {
			seen = true
			if underMemoryPressure(host) {
				closed[domain.ExecutionHostMemoryPressure] = true
			}
			if limit := host.CordonedCount(); count >= limit {
				closed[domain.ExecutionHostCordonedCountFull] = true
				entry.CordonedCount = &domain.CordonedLaunchCount{Running: count, Limit: limit}
			}
		}
		for _, condition := range domain.AllExecutionHostConditions {
			if closed[condition] {
				entry.Conditions = append(entry.Conditions, condition)
			}
		}
		considered = append(considered, entry)
		if host.ID == admission.ExecutionHostID && len(entry.Conditions) == 0 {
			open = true
		}
	}
	if !seen {
		return fmt.Errorf("place cordoned check %q on host %q: %w", admission.InvocationID, admission.ExecutionHostID, ErrNotFound)
	}
	createdAt, err := tx.runTaskCreatedAt(ctx, admission.RunID)
	if err != nil {
		return fmt.Errorf("place cordoned check %q: %w", admission.InvocationID, err)
	}
	self := launchWait{
		invocation: admission.InvocationID, resource: LaunchWaitCordonedLaunch,
		run: admission.RunID, taskCreatedAt: createdAt,
	}
	ahead, err := tx.launchesAhead(ctx, LaunchWaitCordonedLaunch, self, holders, admission.AdmittedAt)
	if err != nil {
		return fmt.Errorf("place cordoned check %q: %w", admission.InvocationID, err)
	}
	if ahead > 0 || !open {
		return fmt.Errorf("cordoned check %q: host %q open %t, %d older cordoned launches wait ahead: %w",
			admission.InvocationID, admission.ExecutionHostID, open, ahead,
			&domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{Hosts: considered, Ahead: ahead}})
	}
	return nil
}

// EndCordonedCheck ends the verification's admission, so its place frees.
// The caller records it only once every check the verification ran has a
// proven end. Ending an admission that has none, or one already ended, is
// a no-op.
func (tx *WriteTx) EndCordonedCheck(ctx context.Context, invocation domain.InvocationID, at time.Time) error {
	if _, err := tx.tx.ExecContext(ctx, endCordonedCheckSQL, invocation, formatTime(at)); err != nil {
		return fmt.Errorf("end cordoned check %q: %w", invocation, err)
	}
	return nil
}

// CordonedCheckAdmission returns the verification's admission, if any. A
// stored row that fails validation fails the read.
func (tx *ReadTx) CordonedCheckAdmission(
	ctx context.Context, invocation domain.InvocationID,
) (domain.CordonedCheckAdmission, bool, error) {
	admission, err := scanCordonedCheck(tx.tx.QueryRowContext(ctx, selectCordonedCheckSQL+` WHERE invocation_id = ?`, invocation))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CordonedCheckAdmission{}, false, nil
	}
	if err != nil {
		return domain.CordonedCheckAdmission{}, false, fmt.Errorf("read cordoned check %q: %w", invocation, err)
	}
	return admission, true, nil
}

// ListOpenCordonedChecks returns every check admission that holds a place,
// for the end-of-task release.
func (tx *ReadTx) ListOpenCordonedChecks(ctx context.Context) ([]domain.CordonedCheckAdmission, error) {
	return tx.openCordonedChecks(ctx)
}

// openCordonedChecks returns every check admission that holds a place.
func (tx *ReadTx) openCordonedChecks(ctx context.Context) ([]domain.CordonedCheckAdmission, error) {
	rows, err := tx.tx.QueryContext(ctx, selectCordonedCheckSQL+` WHERE ended_at IS NULL ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("list open cordoned checks: %w", err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var open []domain.CordonedCheckAdmission
	for rows.Next() {
		admission, err := scanCordonedCheck(rows)
		if err != nil {
			return nil, fmt.Errorf("list open cordoned checks: %w", err)
		}
		open = append(open, admission)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open cordoned checks: %w", err)
	}
	return open, nil
}

func scanCordonedCheck(row interface{ Scan(...any) error }) (domain.CordonedCheckAdmission, error) {
	var (
		admission         domain.CordonedCheckAdmission
		admittedAt        string
		endedAt           sql.NullString
		class, host, mode string
	)
	if err := row.Scan(&admission.InvocationID, &admission.RunID, &class, &host,
		&admission.BackendConfigurationDigest, &mode, &admission.Commands, &admittedAt, &endedAt); err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	admission.IsolationClass = domain.RunnerBackendClass(class)
	admission.ExecutionHostID = domain.ExecutionHostID(host)
	admission.OperatingMode = domain.OperatingMode(mode)
	var err error
	if admission.AdmittedAt, err = parseTime(admittedAt); err != nil {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("admitted_at: %w", err)
	}
	if endedAt.Valid {
		ended, err := parseTime(endedAt.String)
		if err != nil {
			return domain.CordonedCheckAdmission{}, fmt.Errorf("ended_at: %w", err)
		}
		admission.EndedAt = &ended
	}
	if err := admission.Validate(); err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	return admission, nil
}

// RecordVerificationCommands records where each command of a verification
// ran. The engine derives commands from the verifier's report in the
// transaction that stores the report's verdict. A verification's rows are
// written once: a replay of the same verdict writes nothing new.
func (tx *WriteTx) RecordVerificationCommands(ctx context.Context, commands []domain.VerificationCommand) error {
	for _, command := range commands {
		if err := command.Validate(); err != nil {
			return fmt.Errorf("record verification command: %w", err)
		}
		if _, err := tx.tx.ExecContext(ctx, putVerificationCommandSQL,
			command.InvocationID, command.Ordinal, command.RunID, command.Room,
			command.IsolationClass, command.ExecutionHostID,
		); err != nil {
			return fmt.Errorf("record verification %q command %d: %w", command.InvocationID, command.Ordinal, err)
		}
	}
	return nil
}

// ListRunVerificationCommands returns the commands of every verification of
// run, in the order they were recorded. A stored row that fails validation
// fails the read.
func (tx *ReadTx) ListRunVerificationCommands(
	ctx context.Context, run domain.RunID,
) ([]domain.VerificationCommand, error) {
	rows, err := tx.tx.QueryContext(ctx, listRunVerificationCommandsSQL, run)
	if err != nil {
		return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var commands []domain.VerificationCommand
	for rows.Next() {
		var (
			command     domain.VerificationCommand
			class, host sql.NullString
		)
		if err := rows.Scan(&command.InvocationID, &command.Ordinal, &command.RunID, &command.Room, &class, &host); err != nil {
			return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
		}
		if class.Valid {
			command.IsolationClass = new(domain.RunnerBackendClass(class.String))
		}
		if host.Valid {
			command.ExecutionHostID = new(domain.ExecutionHostID(host.String))
		}
		if err := command.Validate(); err != nil {
			return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
		}
		commands = append(commands, command)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list run %q verification commands: %w", run, err)
	}
	return commands, nil
}
