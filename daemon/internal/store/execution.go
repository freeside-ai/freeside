package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrRepositoryUntrusted = errors.New("admission names a repository with no approved trust profile")

const (
	recordExecutionAdmissionSQL = `
INSERT INTO execution_admissions
    (invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
     agent_digest, enrollment_id, enrollment_generation, execution_host_id, admitted_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (invocation_id) DO NOTHING`
	selectExecutionAdmissionBodySQL = `SELECT body FROM execution_admissions WHERE invocation_id = ?`
	getExecutionAdmissionSQL        = `
SELECT invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
       agent_digest, enrollment_id, enrollment_generation, admitted_at, body
FROM execution_admissions WHERE invocation_id = ?`
	listRunExecutionAdmissionsSQL = `
SELECT invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
       agent_digest, enrollment_id, enrollment_generation, admitted_at, body
FROM execution_admissions WHERE run_id = ? ORDER BY rowid`
	listExecutionAdmissionsSQL = `
SELECT invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
       agent_digest, enrollment_id, enrollment_generation, admitted_at, body
FROM execution_admissions ORDER BY rowid`
	listSlotCandidateExecutionsSQL = `
SELECT admission.invocation_id
FROM execution_admissions AS admission
JOIN outbox AS dispatch
    ON dispatch.idempotency_key = admission.invocation_id
WHERE admission.invocation_id <> ?
  AND dispatch.status IN ('dispatching', 'dispatched')`

	supersedeExecutionAdmissionSQL = `
UPDATE execution_admissions
SET id = ?, auth_identity_id = ?, agent_digest = ?, enrollment_id = ?,
    enrollment_generation = ?, execution_host_id = ?, admitted_at = ?, body = ?
WHERE invocation_id = ? AND id = ?`
	recordSupersededExecutionAdmissionSQL = `
INSERT INTO superseded_execution_admissions
    (admission_id, invocation_id, superseding_admission_id, superseded_at, body)
VALUES (?, ?, ?, ?, ?)`
	listSupersededExecutionAdmissionsSQL = `
SELECT body FROM superseded_execution_admissions WHERE invocation_id = ? ORDER BY rowid`
	executionAttemptStartedSQL = `
SELECT EXISTS (SELECT 1 FROM execution_exports WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM execution_outcomes WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM export_rejections WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM current_import_starts WHERE invocation_id = ?1)`

	listUnstartedDispatchedExecutionsSQL = `
SELECT admission.invocation_id
FROM execution_admissions AS admission
JOIN outbox AS dispatch
    ON dispatch.idempotency_key = admission.invocation_id
WHERE dispatch.status = 'dispatched'
  AND NOT EXISTS (SELECT 1 FROM execution_exports WHERE invocation_id = admission.invocation_id)
  AND NOT EXISTS (SELECT 1 FROM execution_outcomes WHERE invocation_id = admission.invocation_id)
  AND NOT EXISTS (SELECT 1 FROM export_rejections WHERE invocation_id = admission.invocation_id)
  AND NOT EXISTS (SELECT 1 FROM current_import_starts WHERE invocation_id = admission.invocation_id)
  AND NOT EXISTS (
      SELECT 1 FROM run_milestones AS started
      WHERE started.run_id = admission.run_id AND started.kind = 'invocation_started'
        AND started.invocation_id = admission.invocation_id)
ORDER BY admission.rowid`

	listRunExecutionAttemptsSQL = `
SELECT invocation_id, stage_id FROM execution_admissions WHERE run_id = ? ORDER BY rowid`

	recordExecutionExportSQL = `
INSERT INTO execution_exports
    (invocation_id, admission_id, observed_base_sha, head_sha, manifest_digest,
     evidence_manifest_digest, commit_plan_present, recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (invocation_id) DO NOTHING`
	selectExecutionExportBodySQL = `SELECT body FROM execution_exports WHERE invocation_id = ?`
	getExecutionExportSQL        = `
SELECT invocation_id, admission_id, observed_base_sha, head_sha, manifest_digest,
       evidence_manifest_digest, commit_plan_present, recorded_at, body
FROM execution_exports WHERE invocation_id = ?`

	recordCurrentImportStartSQL = `
INSERT INTO current_import_starts (invocation_id, admission_id, body)
VALUES (?, ?, ?)
ON CONFLICT (invocation_id) DO NOTHING`
	selectCurrentImportStartBodySQL = `SELECT body FROM current_import_starts WHERE invocation_id = ?`
	getCurrentImportStartSQL        = `
SELECT invocation_id, admission_id, body
FROM current_import_starts WHERE invocation_id = ?`

	recordExecutionOutcomeSQL = `
INSERT INTO execution_outcomes
    (invocation_id, admission_id, status, summary, cause, recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (invocation_id) DO NOTHING`
	selectExecutionOutcomeBodySQL = `SELECT body FROM execution_outcomes WHERE invocation_id = ?`
	getExecutionOutcomeSQL        = `
SELECT invocation_id, admission_id, status, summary, cause, recorded_at, body
FROM execution_outcomes WHERE invocation_id = ?`

	recordExportRejectionSQL = `
INSERT INTO export_rejections
    (invocation_id, admission_id, recorded_at, body)
VALUES (?, ?, ?, ?)
ON CONFLICT (invocation_id) DO NOTHING`
	selectExportRejectionBodySQL = `SELECT body FROM export_rejections WHERE invocation_id = ?`
	getExportRejectionSQL        = `
SELECT invocation_id, admission_id, recorded_at, body
FROM export_rejections WHERE invocation_id = ?`
)

func (tx *WriteTx) RecordExecutionAdmission(ctx context.Context, admission domain.ExecutionAdmission) error {
	_, err := tx.RecordExecutionAdmissionReserving(ctx, OfferAdmission(admission), nil)
	return err
}

func (tx *WriteTx) RecordExecutionAdmissionReserving(
	ctx context.Context, offers AdmissionOffers, memory *MemoryReservation,
) (domain.ExecutionAdmission, error) {
	if err := offers.validate(); err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission: %w", err)
	}
	invocation := offers.Admissions[0].InvocationID
	if offers.Admissions[0].BackupEncryptionWaiver != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w",
			invocation, domain.ErrBackupEncryptionWaiverUnsupported)
	}
	existing, err := tx.existingBody(ctx, selectExecutionAdmissionBodySQL, invocation)
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
	}
	placement := cordonedPlacement{admission: offers.Admissions[0]}
	if existing == nil {
		if placement, err = tx.placeAdmission(ctx, offers); err != nil {
			return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
		}
	} else {
		for _, offer := range offers.Admissions {
			body, err := encode(offer)
			if err != nil {
				return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
			}
			if body == string(existing) {
				placement.admission = offer
			}
		}
	}
	admission := placement.admission
	body, err := encode(admission)
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
	}
	run, err := tx.requireAdmissionGates(ctx, admission)
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
	}
	if existing != nil {
		if string(existing) != body {
			return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w",
				invocation, ErrImmutableConflict)
		}
		if err := tx.registerAdmittedProject(ctx, run.ProjectID, admission.Base, false); err != nil {
			return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
		}
		return admission, nil
	}
	if err := tx.requireNewAdmissionGates(ctx, run, placement, memory); err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
	}
	identity, agentDigest, enrollmentID, enrollmentGeneration, host := admissionColumns(admission)
	inserted, err := tx.putImmutableInserted(ctx, recordExecutionAdmissionSQL,
		[]any{
			admission.InvocationID, admission.ID, admission.RunID, admission.StageID,
			admission.AttemptID, admission.OperatingMode, identity,
			agentDigest, enrollmentID, enrollmentGeneration, host,
			formatTime(admission.AdmittedAt), body,
		},
		selectExecutionAdmissionBodySQL, []any{admission.InvocationID}, body)
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
	}
	if !inserted {
		return admission, nil
	}
	if err := tx.reserveAdmittedDispatch(ctx, admission); err != nil {
		return domain.ExecutionAdmission{}, err
	}
	if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
		RunID: admission.RunID, Kind: domain.MilestoneInvocationAdmitted,
		InvocationID: &invocation, RecordedAt: admission.AdmittedAt,
	}); err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("record execution admission %q: %w", invocation, err)
	}
	return admission, nil
}

func (tx *WriteTx) requireAdmissionGates(
	ctx context.Context, admission domain.ExecutionAdmission,
) (domain.Run, error) {
	if err := tx.gateAdmission(ctx, admission); err != nil {
		return domain.Run{}, err
	}
	if err := tx.RequireUnattendedAdmissible(ctx, admission); err != nil {
		return domain.Run{}, err
	}
	if err := tx.RequireUncordonedHost(ctx, admission); err != nil {
		return domain.Run{}, err
	}
	if err := tx.RequireBackendConformant(ctx, admission); err != nil {
		return domain.Run{}, err
	}
	return tx.requireRecordedAttempt(ctx, admission)
}

func (tx *WriteTx) requireNewAdmissionGates(
	ctx context.Context, run domain.Run, placement cordonedPlacement, memory *MemoryReservation,
) error {
	admission := placement.admission
	perHost, err := tx.admittedPerHost(ctx, admission)
	if err != nil {
		return err
	}
	if binding := admission.AgentBinding; binding != nil && !perHost {
		if err := tx.RequireGenerationUnmarked(ctx, binding.EnrollmentID, binding.EnrollmentGeneration); err != nil {
			return err
		}
	}
	if err := tx.registerAdmittedProject(ctx, run.ProjectID, admission.Base, true); err != nil {
		return err
	}
	if err := tx.RequireUsagePoolCapacity(ctx, admission); err != nil {
		return err
	}
	if err := tx.requireCordonedPlace(ctx, placement); err != nil {
		return err
	}
	if err := tx.requireSignInPlace(ctx, admission); err != nil {
		return err
	}
	class := domain.RunnerBackendClass(admission.Backend)
	if err := tx.RequireSimulatorFree(ctx, class, admission.Host(), admission.InvocationID); err != nil {
		return err
	}
	if err := tx.RequireDesktopControlFree(ctx, class, admission.Host(), admission.InvocationID); err != nil {
		return err
	}
	return tx.RequireExecutionMemory(ctx, admission, memory)
}

func admissionColumns(
	admission domain.ExecutionAdmission,
) (identity, agentDigest, enrollmentID, enrollmentGeneration any, host domain.ExecutionHostID) {
	if admission.AuthIdentityID != nil {
		identity = *admission.AuthIdentityID
	}
	if binding := admission.AgentBinding; binding != nil {
		agentDigest = string(binding.AgentDigest)
		enrollmentID = binding.EnrollmentID
		enrollmentGeneration = binding.EnrollmentGeneration
	}
	return identity, agentDigest, enrollmentID, enrollmentGeneration, admission.Host()
}

func (tx *WriteTx) reserveAdmittedDispatch(ctx context.Context, admission domain.ExecutionAdmission) error {
	if admission.AuthIdentityID == nil {
		return nil
	}
	if err := tx.MarkOutboxDispatching(ctx, string(admission.InvocationID)); err != nil {
		return fmt.Errorf("reserve execution dispatch %q: %w", admission.InvocationID, err)
	}
	return nil
}

var ErrAdmissionNotSupersedable = errors.New("execution admission cannot be superseded")

func (tx *WriteTx) SupersedeUnstartedExecutionAdmission(
	ctx context.Context, stale domain.ExecutionAdmission, offers AdmissionOffers, memory *MemoryReservation,
) (domain.ExecutionAdmission, error) {
	fail := func(err error) (domain.ExecutionAdmission, error) {
		return domain.ExecutionAdmission{}, fmt.Errorf("supersede execution admission %q: %w", stale.InvocationID, err)
	}
	refuse := func(format string, args ...any) (domain.ExecutionAdmission, error) {
		return fail(fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), ErrAdmissionNotSupersedable))
	}
	if err := offers.validate(); err != nil {
		return fail(err)
	}
	first := offers.Admissions[0]
	if first.BackupEncryptionWaiver != nil {
		return fail(domain.ErrBackupEncryptionWaiverUnsupported)
	}
	if stale.OperatingMode != domain.ModeUnattended || first.OperatingMode != domain.ModeUnattended {
		return refuse("operating modes %q and %q, want unattended", stale.OperatingMode, first.OperatingMode)
	}
	if first.InvocationID != stale.InvocationID || first.RunID != stale.RunID ||
		first.StageID != stale.StageID || first.AttemptID != stale.AttemptID {
		return refuse("fresh admission names invocation %q of run %q, stage %q, attempt %q",
			first.InvocationID, first.RunID, first.StageID, first.AttemptID)
	}
	if first.Base != stale.Base {
		return refuse("fresh admission starts at %s, the stored one at %s", first.Base.BaseSHA, stale.Base.BaseSHA)
	}
	staleBody, err := encode(stale)
	if err != nil {
		return fail(err)
	}
	existing, err := tx.existingBody(ctx, selectExecutionAdmissionBodySQL, stale.InvocationID)
	if err != nil {
		return fail(err)
	}
	if existing == nil {
		return fail(ErrNotFound)
	}
	if string(existing) != staleBody {
		return refuse("the stored admission is not %s", stale.ID)
	}
	var started bool
	if err := tx.tx.QueryRowContext(ctx, executionAttemptStartedSQL, stale.InvocationID).Scan(&started); err != nil {
		return fail(err)
	}
	if started {
		return refuse("the attempt has a recorded export, outcome, or import start")
	}
	placement, err := tx.placeAdmission(ctx, offers)
	if err != nil {
		return fail(err)
	}
	fresh := placement.admission
	if fresh.Host() == stale.Host() && fresh.BackendConfigurationDigest == stale.BackendConfigurationDigest {
		signIn := tx.RequireHostSignIn(ctx, stale)
		if signIn != nil && !errors.Is(signIn, domain.ErrNoAntigravitySignIn) {
			return fail(signIn)
		}
		if signIn == nil {
			return refuse("both admissions bind configuration %s on host %s", stale.BackendConfigurationDigest, stale.Host())
		}
	}
	freshBody, err := encode(fresh)
	if err != nil {
		return fail(err)
	}
	run, err := tx.requireAdmissionGates(ctx, fresh)
	if err != nil {
		return fail(err)
	}
	if err := tx.requireNewAdmissionGates(ctx, run, placement, memory); err != nil {
		return fail(err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordSupersededExecutionAdmissionSQL,
		stale.ID, stale.InvocationID, fresh.ID, formatTime(fresh.AdmittedAt), staleBody); err != nil {
		return fail(err)
	}
	identity, agentDigest, enrollmentID, enrollmentGeneration, host := admissionColumns(fresh)
	result, err := tx.tx.ExecContext(ctx, supersedeExecutionAdmissionSQL,
		fresh.ID, identity, agentDigest, enrollmentID, enrollmentGeneration, host,
		formatTime(fresh.AdmittedAt), freshBody, stale.InvocationID, stale.ID)
	if err != nil {
		return fail(err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fail(err)
	} else if updated != 1 {
		return fail(fmt.Errorf("updated %d rows: %w", updated, errRowInconsistent))
	}
	if err := tx.reserveAdmittedDispatch(ctx, fresh); err != nil {
		return domain.ExecutionAdmission{}, err
	}
	return fresh, nil
}

func (tx *ReadTx) ListSupersededExecutionAdmissions(
	ctx context.Context, id domain.InvocationID,
) ([]domain.ExecutionAdmission, error) {
	rows, err := tx.tx.QueryContext(ctx, listSupersededExecutionAdmissionsSQL, id)
	if err != nil {
		return nil, fmt.Errorf("list superseded execution admissions %q: %w", id, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var admissions []domain.ExecutionAdmission
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, fmt.Errorf("list superseded execution admissions %q: %w", id, err)
		}
		admission, err := decode[domain.ExecutionAdmission](body)
		if err != nil {
			return nil, fmt.Errorf("list superseded execution admissions %q: %w", id, err)
		}
		admissions = append(admissions, admission)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list superseded execution admissions %q: %w", id, err)
	}
	return admissions, nil
}

type ExecutionAttempt struct {
	InvocationID domain.InvocationID
	StageID      domain.StageID
}

func (tx *ReadTx) OpenRunExecutionAttempts(ctx context.Context, runID domain.RunID) ([]ExecutionAttempt, error) {
	rows, err := tx.tx.QueryContext(ctx, listRunExecutionAttemptsSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list execution attempts for run %q: %w", runID, err)
	}
	var attempts []ExecutionAttempt
	for rows.Next() {
		var attempt ExecutionAttempt
		if err := rows.Scan(&attempt.InvocationID, &attempt.StageID); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list execution attempts for run %q: %w", runID, err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("list execution attempts for run %q: %w", runID, err)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	open := attempts[:0]
	for _, attempt := range attempts {
		ended, err := tx.executionTerminal(ctx, attempt.InvocationID)
		if err != nil {
			return nil, err
		}
		if !ended {
			open = append(open, attempt)
		}
	}
	return open, nil
}

func (tx *ReadTx) LookupExecutionAdmission(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionAdmission, bool, error) {
	row := tx.tx.QueryRowContext(ctx, getExecutionAdmissionSQL, id)
	admission, err := tx.scanExecutionAdmission(ctx, row)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ExecutionAdmission{}, false, nil
	case err != nil:
		return domain.ExecutionAdmission{}, false, fmt.Errorf("get execution admission %q: %w", id, err)
	}
	if admission.InvocationID != id {
		return domain.ExecutionAdmission{}, false,
			fmt.Errorf("get execution admission %q: %w", id, errRowInconsistent)
	}
	return admission, true, nil
}

func (tx *ReadTx) GetExecutionAdmission(ctx context.Context, id domain.InvocationID) (domain.ExecutionAdmission, error) {
	admission, found, err := tx.LookupExecutionAdmission(ctx, id)
	if err != nil {
		return domain.ExecutionAdmission{}, err
	}
	if !found {
		return domain.ExecutionAdmission{}, fmt.Errorf("get execution admission %q: %w", id, ErrNotFound)
	}
	return admission, nil
}

func (tx *ReadTx) getExecutionAdmissionForWrite(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionAdmission, error) {
	admission, err := scanExecutionAdmissionRecord(tx.tx.QueryRowContext(ctx, getExecutionAdmissionSQL, id))
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf(
			"get execution admission %q: %w", id, notFoundOr(err))
	}
	if admission.InvocationID != id {
		return domain.ExecutionAdmission{}, fmt.Errorf(
			"get execution admission %q: %w", id, errRowInconsistent)
	}
	if err := tx.gateAdmission(ctx, admission); err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf("get execution admission %q: %w", id, err)
	}
	return admission, nil
}

func (tx *ReadTx) GetExecutionAdmissionRecord(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionAdmission, error) {
	admission, err := scanExecutionAdmissionRecord(
		tx.tx.QueryRowContext(ctx, getExecutionAdmissionSQL, id),
	)
	if err != nil {
		return domain.ExecutionAdmission{}, fmt.Errorf(
			"get execution admission record %q: %w", id, notFoundOr(err))
	}
	if admission.InvocationID != id {
		return domain.ExecutionAdmission{}, fmt.Errorf(
			"get execution admission record %q: %w", id, errRowInconsistent)
	}
	return admission, nil
}

func (tx *ReadTx) ListUnstartedDispatchedExecutions(ctx context.Context) ([]domain.InvocationID, error) {
	ids, err := queryIDs[domain.InvocationID](ctx, tx, listUnstartedDispatchedExecutionsSQL)
	if err != nil {
		return nil, fmt.Errorf("list dispatched executions with nothing recorded: %w", err)
	}
	return ids, nil
}

func (tx *ReadTx) ListRunExecutionAdmissions(ctx context.Context, runID domain.RunID) ([]domain.ExecutionAdmission, error) {
	return tx.listRunExecutionAdmissions(ctx, runID, true)
}

func (tx *ReadTx) ListRunExecutionAdmissionRecords(
	ctx context.Context, runID domain.RunID,
) ([]domain.ExecutionAdmission, error) {
	return tx.listRunExecutionAdmissions(ctx, runID, false)
}

const listTaskExecutionAdmissionsSQL = `
SELECT invocation_id FROM execution_admissions
WHERE run_id IN (SELECT id FROM runs WHERE task_id = ?)
ORDER BY rowid`

func (tx *ReadTx) ListTaskExecutionAdmissionRecords(
	ctx context.Context, taskID domain.TaskID,
) ([]domain.ExecutionAdmission, error) {
	ids, err := queryIDs[domain.InvocationID](ctx, tx, listTaskExecutionAdmissionsSQL, string(taskID))
	if err != nil {
		return nil, fmt.Errorf("list execution admission records for task %q: %w", taskID, err)
	}
	admissions := make([]domain.ExecutionAdmission, 0, len(ids))
	for _, id := range ids {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("list execution admission records for task %q: %w", taskID, err)
		}
		admissions = append(admissions, admission)
	}
	return admissions, nil
}

func (tx *ReadTx) listRunExecutionAdmissions(
	ctx context.Context, runID domain.RunID, currentPolicy bool,
) ([]domain.ExecutionAdmission, error) {
	rows, err := tx.tx.QueryContext(ctx, listRunExecutionAdmissionsSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list execution admissions for run %q: %w", runID, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var admissions []domain.ExecutionAdmission
	for rows.Next() {
		var admission domain.ExecutionAdmission
		if currentPolicy {
			admission, err = tx.scanExecutionAdmission(ctx, rows)
		} else {
			admission, err = scanExecutionAdmissionRecord(rows)
		}
		if err != nil {
			return nil, fmt.Errorf("list execution admissions for run %q: %w", runID, err)
		}
		admissions = append(admissions, admission)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list execution admissions for run %q: %w", runID, err)
	}
	return admissions, nil
}

func (tx *ReadTx) scanExecutionAdmission(ctx context.Context, row scanner) (domain.ExecutionAdmission, error) {
	admission, err := scanExecutionAdmissionRecord(row)
	if err != nil {
		return domain.ExecutionAdmission{}, err
	}
	if err := tx.gateReconstructedAdmission(ctx, admission); err != nil {
		return domain.ExecutionAdmission{}, err
	}
	return admission, nil
}

func scanExecutionAdmissionRecord(row scanner) (domain.ExecutionAdmission, error) {
	var (
		invocationID         string
		id                   string
		runID                string
		stageID              string
		attemptID            string
		operatingMode        string
		authIdentityID       sql.NullString
		agentDigest          sql.NullString
		enrollmentID         sql.NullString
		enrollmentGeneration sql.NullInt64
		admittedAt           string
		body                 []byte
	)
	if err := row.Scan(&invocationID, &id, &runID, &stageID, &attemptID,
		&operatingMode, &authIdentityID, &agentDigest, &enrollmentID,
		&enrollmentGeneration, &admittedAt, &body); err != nil {
		return domain.ExecutionAdmission{}, err
	}
	admission, err := decode[domain.ExecutionAdmission](body)
	if err != nil {
		return domain.ExecutionAdmission{}, err
	}
	if string(admission.InvocationID) != invocationID || string(admission.ID) != id ||
		string(admission.RunID) != runID || string(admission.StageID) != stageID ||
		string(admission.AttemptID) != attemptID ||
		string(admission.OperatingMode) != operatingMode ||
		!authIdentityColumnEqual(authIdentityID, admission.AuthIdentityID) ||
		!agentBindingColumnsEqual(agentDigest, enrollmentID, enrollmentGeneration, admission.AgentBinding) ||
		!timeColumnEqual(admittedAt, admission.AdmittedAt) {
		return domain.ExecutionAdmission{}, errRowInconsistent
	}
	return admission, nil
}

func agentBindingColumnsEqual(
	agentDigest, enrollmentID sql.NullString, generation sql.NullInt64,
	want *domain.AdmissionAgentBinding,
) bool {
	if want == nil {
		return !agentDigest.Valid && !enrollmentID.Valid && !generation.Valid
	}
	return agentDigest.Valid && agentDigest.String == string(want.AgentDigest) &&
		enrollmentID.Valid && enrollmentID.String == string(want.EnrollmentID) &&
		generation.Valid && generation.Int64 == int64(want.EnrollmentGeneration)
}

func authIdentityColumnEqual(column sql.NullString, want *domain.AuthIdentityID) bool {
	if !column.Valid || want == nil {
		return !column.Valid && want == nil
	}
	return column.String == string(*want)
}

func evidenceDigestColumnEqual(column sql.NullString, want *domain.Digest) bool {
	if !column.Valid || want == nil {
		return !column.Valid && want == nil
	}
	return column.String == string(*want)
}

func (tx *ReadTx) gateAdmission(ctx context.Context, admission domain.ExecutionAdmission) error {
	return tx.gateAdmissionWithReviewConfigurationRecovery(ctx, admission, false)
}

func (tx *ReadTx) gateReconstructedAdmission(
	ctx context.Context, admission domain.ExecutionAdmission,
) error {
	return tx.gateAdmissionWithReviewConfigurationRecovery(ctx, admission, true)
}

func (tx *ReadTx) gateTaskLineSelection(
	ctx context.Context, invocationID domain.InvocationID, runID domain.RunID, binding domain.AdmissionAgentBinding,
) (domain.TaskLine, error) {
	if binding.SelectionSource != domain.AgentSelectionSourceTaskLine {
		return domain.TaskLine{}, nil
	}
	line, err := tx.GetTaskLine(ctx, binding.SelectionRecordID)
	if errors.Is(err, ErrNotFound) {
		return domain.TaskLine{}, fmt.Errorf("admission %q cites task line %q, which is not recorded: %w",
			invocationID, binding.SelectionRecordID, domain.ErrAdmissionDerivationMismatch)
	}
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("admission %q cites task line %q: %w",
			invocationID, binding.SelectionRecordID, err)
	}
	if line.Cleared {
		return domain.TaskLine{}, fmt.Errorf("admission %q cites task line %q, which names no agent: %w",
			invocationID, line.ID, domain.ErrAdmissionDerivationMismatch)
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return domain.TaskLine{}, fmt.Errorf("admission %q: %w", invocationID, err)
	}
	if line.TaskID != run.TaskID {
		return domain.TaskLine{}, fmt.Errorf("admission %q cites task line %q of task %q, its run belongs to task %q: %w",
			invocationID, line.ID, line.TaskID, run.TaskID, domain.ErrAdmissionDerivationMismatch)
	}
	return line, nil
}

func (tx *ReadTx) gateCardSelection(
	ctx context.Context, invocationID domain.InvocationID, runID domain.RunID, binding domain.AdmissionAgentBinding,
) (domain.AlternateAgentRetry, error) {
	if binding.SelectionSource != domain.AgentSelectionSourceCard {
		return domain.AlternateAgentRetry{}, nil
	}
	record, err := tx.GetAlternateAgentRetry(ctx, binding.SelectionRecordID)
	if errors.Is(err, ErrNotFound) {
		return domain.AlternateAgentRetry{}, fmt.Errorf("admission %q cites card record %q, which is not recorded: %w",
			invocationID, binding.SelectionRecordID, domain.ErrAdmissionDerivationMismatch)
	}
	if err != nil {
		return domain.AlternateAgentRetry{}, fmt.Errorf("admission %q cites card record %q: %w",
			invocationID, binding.SelectionRecordID, err)
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return domain.AlternateAgentRetry{}, fmt.Errorf("admission %q: %w", invocationID, err)
	}
	if record.TaskID != run.TaskID || record.ParkedMove() {
		return domain.AlternateAgentRetry{}, fmt.Errorf("admission %q cites card record %q, not a card retry of task %q: %w",
			invocationID, record.ID, run.TaskID, domain.ErrAdmissionDerivationMismatch)
	}
	return record, nil
}

func (tx *ReadTx) TrustedProfile(
	ctx context.Context, repo string, repositoryID int64,
) (domain.AutomationTrustProfile, error) {
	profile, err := tx.LatestTrustProfile(ctx, repo)
	if errors.Is(err, ErrNotFound) {
		return domain.AutomationTrustProfile{}, fmt.Errorf("no approved trust profile for %q: %w",
			repo, ErrRepositoryUntrusted)
	}
	if err != nil {
		return domain.AutomationTrustProfile{}, fmt.Errorf("trusted profile for %q: %w", repo, err)
	}
	if profile.RepositoryID != repositoryID {
		return domain.AutomationTrustProfile{}, fmt.Errorf("repository %d: trusted profile for %q names %d: %w",
			repositoryID, repo, profile.RepositoryID, domain.ErrRepositoryIdentityMismatch)
	}
	return profile, nil
}

func (tx *ReadTx) gateAdmissionWithReviewConfigurationRecovery(
	ctx context.Context, admission domain.ExecutionAdmission, allowReviewConfigurationRecovery bool,
) error {
	policy := tx.admissionPolicy
	if admission.OperatingMode == domain.ModeUnattended {
		health, err := tx.transactionBackupHealth(ctx)
		if err != nil {
			return fmt.Errorf("backup health: %w", err)
		}
		policy.BackupHealth = health
	}
	if err := domain.AdmittedUnder(admission, policy); err != nil {
		return err
	}
	if admission.AuthIdentityID != nil {
		if _, err := tx.GetAuthIdentity(ctx, *admission.AuthIdentityID); err != nil {
			return fmt.Errorf("admission %q names auth identity %q: %w",
				admission.InvocationID, *admission.AuthIdentityID, err)
		}
	}
	if binding := admission.AgentBinding; binding != nil {
		enrollment, err := tx.GetClientEnrollment(ctx, binding.EnrollmentID)
		if err != nil {
			return fmt.Errorf("admission %q names enrollment %q: %w",
				admission.InvocationID, binding.EnrollmentID, err)
		}
		if admission.AuthIdentityID == nil || enrollment.AuthIdentityID != *admission.AuthIdentityID {
			return fmt.Errorf("admission %q enrollment %q belongs to identity %q: %w",
				admission.InvocationID, binding.EnrollmentID, enrollment.AuthIdentityID,
				domain.ErrAdmissionDerivationMismatch)
		}
		if admission.CredentialMode != enrollment.CredentialMode {
			return fmt.Errorf("admission %q credential mode %q, enrollment carries %q: %w",
				admission.InvocationID, admission.CredentialMode, enrollment.CredentialMode,
				domain.ErrAdmissionDerivationMismatch)
		}
		generation, err := tx.GetEnrollmentGeneration(ctx, binding.EnrollmentID, binding.EnrollmentGeneration)
		if err != nil {
			return fmt.Errorf("admission %q names enrollment generation %q/%d: %w",
				admission.InvocationID, binding.EnrollmentID, binding.EnrollmentGeneration, err)
		}
		if err := domain.CheckAdmissionStoreBinding(*binding, enrollment.AuthMethod, generation); err != nil {
			return fmt.Errorf("admission %q: %w", admission.InvocationID, err)
		}
		if signedIn := generation.ExecutionHostID; signedIn != "" && signedIn != admission.Host() {
			return fmt.Errorf("admission %q runs on host %q with host %q's sign-in: %w",
				admission.InvocationID, admission.Host(), signedIn, domain.ErrAdmissionDerivationMismatch)
		}
		if _, err := tx.gateTaskLineSelection(ctx, admission.InvocationID, admission.RunID, *binding); err != nil {
			return err
		}
	}
	attempt, attemptErr := tx.GetProductionAttemptByRun(ctx, admission.RunID)
	if attemptErr != nil && !errors.Is(attemptErr, ErrNotFound) {
		return fmt.Errorf("admission %q capability retry attempt: %w", admission.InvocationID, attemptErr)
	}
	if binding := admission.AgentBinding; binding != nil {
		card, err := tx.gateCardSelection(ctx, admission.InvocationID, admission.RunID, *binding)
		if err != nil {
			return err
		}
		if card.ID != "" && (attemptErr != nil || attempt.AlternateAgentRetryID == nil ||
			*attempt.AlternateAgentRetryID != card.ID) {
			return fmt.Errorf("admission %q cites card record %q, which its attempt does not: %w",
				admission.InvocationID, card.ID, domain.ErrAdmissionDerivationMismatch)
		}
	}
	attemptManifest := attempt.CapabilityManifestDigest
	if (attemptManifest == nil) != (admission.CapabilityManifestDigest == nil) {
		return fmt.Errorf("admission %q capability manifest presence disagrees with attempt: %w",
			admission.InvocationID, domain.ErrAdmissionDerivationMismatch)
	}
	if admission.CapabilityManifestDigest != nil {
		if attemptErr != nil {
			return fmt.Errorf("admission %q capability retry attempt: %w", admission.InvocationID, attemptErr)
		}
		if *attemptManifest != *admission.CapabilityManifestDigest {
			return fmt.Errorf("admission %q capability manifest attempt binding: %w",
				admission.InvocationID, domain.ErrAdmissionDerivationMismatch)
		}
		resolved, err := tx.GetResolvedPolicy(ctx, admission.RunID)
		if err != nil {
			return fmt.Errorf("admission %q capability retry policy: %w", admission.InvocationID, err)
		}
		manifests, err := domain.CapabilityManifestsFromPolicy(resolved)
		if err != nil {
			return fmt.Errorf("admission %q capability retry policy: %w", admission.InvocationID, err)
		}
		matched := false
		for _, manifest := range manifests {
			if manifest.Digest == *admission.CapabilityManifestDigest &&
				manifest.EgressProfile == admission.EgressProfile {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("admission %q capability manifest is not policy-derived: %w",
				admission.InvocationID, domain.ErrAdmissionDerivationMismatch)
		}
	}
	if !admission.RequiresTrustProfile() {
		return nil
	}
	profile, err := tx.TrustedProfile(ctx, admission.Base.Repo, admission.Base.RepositoryID)
	if err != nil {
		return fmt.Errorf("admission %q: %w", admission.InvocationID, err)
	}
	if admission.TrustProfileDigest == nil || *admission.TrustProfileDigest != profile.ProfileDigest {
		if allowReviewConfigurationRecovery && admission.TrustProfileDigest != nil {
			transition, found, recoveryErr := tx.LatestReviewConfigurationRecoveryTransition(
				ctx, admission.RunID,
			)
			if recoveryErr != nil &&
				!errors.Is(recoveryErr, domain.ErrReviewConfigRecoveryIneffective) {
				return recoveryErr
			}
			if recoveryErr == nil && found &&
				transition.SupersededProfileDigest == *admission.TrustProfileDigest {
				return nil
			}
		}
		return fmt.Errorf("admission %q was admitted under trust profile %v, %q now activates %s: %w",
			admission.InvocationID, admission.TrustProfileDigest,
			admission.Base.Repo, profile.ProfileDigest, domain.ErrTrustProfileSuperseded)
	}
	return nil
}

func (tx *ReadTx) transactionBackupHealth(ctx context.Context) (*domain.BackupHealth, error) {
	if tx.backupHealthEvaluated {
		return tx.backupHealth, tx.backupHealthErr
	}
	tx.backupHealthEvaluated = true
	if tx.backupHealthSource == nil {
		return nil, nil
	}
	state, err := tx.backupHealthContext(ctx)
	if err != nil {
		tx.backupHealthErr = err
		return nil, err
	}
	health, err := tx.backupHealthSource.BackupHealth(ctx, state)
	if err != nil {
		tx.backupHealthErr = err
		return nil, err
	}
	tx.backupHealth = &health
	return tx.backupHealth, nil
}

func (tx *InternalTx) requireRecordedAttempt(
	ctx context.Context, admission domain.ExecutionAdmission,
) (domain.Run, error) {
	run, err := tx.GetRun(ctx, admission.RunID)
	if err != nil {
		return domain.Run{}, err
	}
	if err := tx.requireBoundInputs(ctx, admission); err != nil {
		return domain.Run{}, err
	}
	if admission.SpecDigest != run.SpecDigest || admission.PolicyDigest != run.PolicyDigest {
		return domain.Run{}, fmt.Errorf(
			"admission %q names spec %s and policy %s, run %q is bound to %s and %s: %w",
			admission.InvocationID, admission.SpecDigest, admission.PolicyDigest,
			run.ID, run.SpecDigest, run.PolicyDigest, domain.ErrParentKeyMismatch)
	}
	for _, stage := range run.Stages {
		if stage.ID != admission.StageID {
			continue
		}
		for _, attempt := range stage.Attempts {
			if attempt.InvocationID != admission.InvocationID {
				continue
			}
			if attempt.ID != admission.AttemptID {
				return domain.Run{}, fmt.Errorf("run %q binds invocation %q to attempt %q, admission names %q: %w",
					run.ID, admission.InvocationID, attempt.ID, admission.AttemptID, domain.ErrParentKeyMismatch)
			}
			return run, nil
		}
	}
	return domain.Run{}, fmt.Errorf("run %q carries no attempt %q for invocation %q in stage %q: %w",
		run.ID, admission.AttemptID, admission.InvocationID, admission.StageID, domain.ErrParentKeyMismatch)
}

func (tx *InternalTx) requireBoundInputs(ctx context.Context, admission domain.ExecutionAdmission) error {
	invocation, err := tx.GetAgentInvocation(ctx, admission.InvocationID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	bound, err := invocation.ComputeInputDigest()
	if err != nil {
		return err
	}
	if admission.InputDigest != bound {
		return fmt.Errorf("admission %q names input digest %s, invocation binds %s: %w",
			admission.InvocationID, admission.InputDigest, bound, domain.ErrParentKeyMismatch)
	}
	return nil
}

func (tx *WriteTx) RecordExecutionExport(ctx context.Context, export domain.ExecutionExport) error {
	return tx.recordExecutionExport(ctx, export, true)
}

func (tx *WriteTx) RecordExecutionExportRecord(
	ctx context.Context, export domain.ExecutionExport,
) error {
	return tx.recordExecutionExport(ctx, export, false)
}

func (tx *WriteTx) recordExecutionExport(
	ctx context.Context, export domain.ExecutionExport, requireCurrent bool,
) error {
	body, err := encode(export)
	if err != nil {
		return fmt.Errorf("record execution export %q: %w", export.InvocationID, err)
	}
	var admission domain.ExecutionAdmission
	if requireCurrent {
		admission, err = tx.getExecutionAdmissionForWrite(ctx, export.InvocationID)
	} else {
		admission, err = tx.GetExecutionAdmissionRecord(ctx, export.InvocationID)
	}
	if err != nil {
		return fmt.Errorf("record execution export %q: %w", export.InvocationID, err)
	}
	if err := domain.ValidateExportBinding(admission, export); err != nil {
		return fmt.Errorf("record execution export %q: %w", export.InvocationID, err)
	}
	if err := tx.requireExecutionAuthorityAbsent(
		ctx, selectExecutionOutcomeBodySQL, export.InvocationID, "outcome",
	); err != nil {
		return fmt.Errorf("record execution export %q: %w", export.InvocationID, err)
	}
	var evidence any
	if export.EvidenceManifestDigest != nil {
		evidence = string(*export.EvidenceManifestDigest)
	}
	inserted, err := tx.putImmutableInserted(ctx, recordExecutionExportSQL,
		[]any{
			export.InvocationID, export.AdmissionID, export.ObservedBaseSHA, export.HeadSHA,
			export.ManifestDigest, evidence, export.CommitPlanPresent,
			formatTime(export.RecordedAt), body,
		},
		selectExecutionExportBodySQL, []any{export.InvocationID}, body)
	if err != nil {
		return fmt.Errorf("record execution export %q: %w", export.InvocationID, err)
	}
	if !inserted {
		return nil
	}
	invocation := export.InvocationID
	if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
		RunID: admission.RunID, Kind: domain.MilestoneExecutionExportRecorded,
		InvocationID: &invocation, RecordedAt: export.RecordedAt,
	}); err != nil {
		return fmt.Errorf("record execution export %q: %w", export.InvocationID, err)
	}
	return nil
}

func (tx *ReadTx) GetExecutionExport(ctx context.Context, id domain.InvocationID) (domain.ExecutionExport, error) {
	return tx.getExecutionExport(ctx, id, true)
}

func (tx *ReadTx) GetExecutionExportRecord(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionExport, error) {
	return tx.getExecutionExport(ctx, id, false)
}

func (tx *ReadTx) getExecutionExport(
	ctx context.Context, id domain.InvocationID, requireCurrent bool,
) (domain.ExecutionExport, error) {
	var (
		invocationID    string
		admissionID     string
		observedBaseSHA string
		headSHA         string
		manifestDigest  string
		evidenceDigest  sql.NullString
		commitPlan      bool
		recordedAt      string
		body            []byte
	)
	err := tx.tx.QueryRowContext(ctx, getExecutionExportSQL, id).
		Scan(&invocationID, &admissionID, &observedBaseSHA, &headSHA, &manifestDigest,
			&evidenceDigest, &commitPlan, &recordedAt, &body)
	if err != nil {
		return domain.ExecutionExport{}, fmt.Errorf("get execution export %q: %w", id, notFoundOr(err))
	}
	export, err := decode[domain.ExecutionExport](body)
	if err != nil {
		return domain.ExecutionExport{}, fmt.Errorf("get execution export %q: %w", id, err)
	}
	if export.InvocationID != id || string(export.InvocationID) != invocationID ||
		string(export.AdmissionID) != admissionID ||
		export.ObservedBaseSHA != observedBaseSHA || export.HeadSHA != headSHA ||
		string(export.ManifestDigest) != manifestDigest ||
		!evidenceDigestColumnEqual(evidenceDigest, export.EvidenceManifestDigest) ||
		export.CommitPlanPresent != commitPlan ||
		!timeColumnEqual(recordedAt, export.RecordedAt) {
		return domain.ExecutionExport{}, fmt.Errorf("get execution export %q: %w", id, errRowInconsistent)
	}
	var admission domain.ExecutionAdmission
	if requireCurrent {
		admission, err = tx.GetExecutionAdmission(ctx, id)
	} else {
		admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
	}
	if err != nil {
		return domain.ExecutionExport{}, fmt.Errorf("get execution export %q: %w", id, err)
	}
	if err := domain.ValidateExportBinding(admission, export); err != nil {
		return domain.ExecutionExport{}, fmt.Errorf("get execution export %q: %w", id, err)
	}
	return export, nil
}

func (tx *InternalTx) RecordCurrentImportStart(
	ctx context.Context, start domain.CurrentImportStart,
) error {
	body, err := encode(start)
	if err != nil {
		return fmt.Errorf("record current import start %q: %w", start.InvocationID, err)
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, start.InvocationID)
	if err != nil {
		return fmt.Errorf("record current import start %q: %w", start.InvocationID, err)
	}
	if err := domain.ValidateCurrentImportStartBinding(admission, start); err != nil {
		return fmt.Errorf("record current import start %q: %w", start.InvocationID, err)
	}
	if err := tx.putImmutable(ctx, recordCurrentImportStartSQL,
		[]any{start.InvocationID, start.AdmissionID, body},
		selectCurrentImportStartBodySQL, []any{start.InvocationID}, body); err != nil {
		return fmt.Errorf("record current import start %q: %w", start.InvocationID, err)
	}
	return nil
}

func (tx *ReadTx) GetCurrentImportStart(
	ctx context.Context, id domain.InvocationID,
) (domain.CurrentImportStart, error) {
	var invocationID, admissionID string
	var body []byte
	err := tx.tx.QueryRowContext(ctx, getCurrentImportStartSQL, id).
		Scan(&invocationID, &admissionID, &body)
	if err != nil {
		return domain.CurrentImportStart{}, fmt.Errorf(
			"get current import start %q: %w", id, notFoundOr(err))
	}
	start, err := decode[domain.CurrentImportStart](body)
	if err != nil {
		return domain.CurrentImportStart{}, fmt.Errorf(
			"get current import start %q: %w", id, err)
	}
	if start.InvocationID != id || invocationID != string(start.InvocationID) ||
		admissionID != string(start.AdmissionID) {
		return domain.CurrentImportStart{}, fmt.Errorf(
			"get current import start %q: %w", id, errRowInconsistent)
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err != nil {
		return domain.CurrentImportStart{}, fmt.Errorf(
			"get current import start %q: %w", id, err)
	}
	if err := domain.ValidateCurrentImportStartBinding(admission, start); err != nil {
		return domain.CurrentImportStart{}, fmt.Errorf(
			"get current import start %q: %w", id, err)
	}
	return start, nil
}

func (tx *WriteTx) RecordExecutionOutcome(
	ctx context.Context, outcome domain.ExecutionOutcome,
) error {
	body, err := encode(outcome)
	if err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, outcome.InvocationID)
	if err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	if err := domain.ValidateOutcomeBinding(admission, outcome); err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	if err := tx.requireExecutionAuthorityAbsent(
		ctx, selectExecutionExportBodySQL, outcome.InvocationID, "export",
	); err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	inserted, err := tx.putImmutableInserted(ctx, recordExecutionOutcomeSQL,
		[]any{
			outcome.InvocationID, outcome.AdmissionID, outcome.Status,
			outcome.Summary, outcome.Cause, formatTime(outcome.RecordedAt), body,
		},
		selectExecutionOutcomeBodySQL, []any{outcome.InvocationID}, body)
	if err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	if !inserted {
		return nil
	}
	invocation := outcome.InvocationID
	status := outcome.Status
	if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
		RunID: admission.RunID, Kind: domain.MilestoneExecutionOutcomeRecorded,
		InvocationID: &invocation, Outcome: &status, RecordedAt: outcome.RecordedAt,
	}); err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	return nil
}

func (tx *InternalTx) requireExecutionAuthorityAbsent(
	ctx context.Context, query string, id domain.InvocationID, authority string,
) error {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, query, id).Scan(&body)
	switch {
	case err == nil:
		return fmt.Errorf("execution %s already exists: %w",
			authority, ErrImmutableConflict)
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		return fmt.Errorf("check execution %s: %w", authority, err)
	}
}

func (tx *ReadTx) GetExecutionOutcome(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionOutcome, error) {
	return tx.getExecutionOutcome(ctx, id, true)
}

func (tx *ReadTx) GetExecutionOutcomeRecord(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionOutcome, error) {
	return tx.getExecutionOutcome(ctx, id, false)
}

func (tx *ReadTx) getExecutionOutcome(
	ctx context.Context, id domain.InvocationID, requireCurrent bool,
) (domain.ExecutionOutcome, error) {
	var (
		invocationID string
		admissionID  string
		status       string
		summary      string
		cause        string
		recordedAt   string
		body         []byte
	)
	err := tx.tx.QueryRowContext(ctx, getExecutionOutcomeSQL, id).
		Scan(&invocationID, &admissionID, &status, &summary, &cause, &recordedAt, &body)
	if err != nil {
		return domain.ExecutionOutcome{}, fmt.Errorf(
			"get execution outcome %q: %w", id, notFoundOr(err))
	}
	outcome, err := decode[domain.ExecutionOutcome](body)
	if err != nil {
		return domain.ExecutionOutcome{}, fmt.Errorf("get execution outcome %q: %w", id, err)
	}
	if outcome.InvocationID != id || invocationID != string(outcome.InvocationID) ||
		admissionID != string(outcome.AdmissionID) ||
		status != string(outcome.Status) || summary != outcome.Summary ||
		cause != string(outcome.Cause) ||
		!timeColumnEqual(recordedAt, outcome.RecordedAt) {
		return domain.ExecutionOutcome{}, fmt.Errorf(
			"get execution outcome %q: %w", id, errRowInconsistent)
	}
	var admission domain.ExecutionAdmission
	if requireCurrent {
		admission, err = tx.GetExecutionAdmission(ctx, id)
	} else {
		admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
	}
	if err != nil {
		return domain.ExecutionOutcome{}, fmt.Errorf("get execution outcome %q: %w", id, err)
	}
	if err := domain.ValidateOutcomeBinding(admission, outcome); err != nil {
		return domain.ExecutionOutcome{}, fmt.Errorf("get execution outcome %q: %w", id, err)
	}
	return outcome, nil
}

func (tx *WriteTx) RecordExportRejection(
	ctx context.Context, rejection domain.ExportRejection,
) error {
	body, err := encode(rejection)
	if err != nil {
		return fmt.Errorf("record export rejection %q: %w", rejection.InvocationID, err)
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, rejection.InvocationID)
	if err != nil {
		return fmt.Errorf("record export rejection %q: %w", rejection.InvocationID, err)
	}
	if err := domain.ValidateExportRejectionBinding(admission, rejection); err != nil {
		return fmt.Errorf("record export rejection %q: %w", rejection.InvocationID, err)
	}
	if err := tx.putImmutable(ctx, recordExportRejectionSQL,
		[]any{
			rejection.InvocationID, rejection.AdmissionID,
			formatTime(rejection.RecordedAt), body,
		},
		selectExportRejectionBodySQL, []any{rejection.InvocationID}, body); err != nil {
		return fmt.Errorf("record export rejection %q: %w", rejection.InvocationID, err)
	}
	return nil
}

func (tx *ReadTx) GetExportRejection(
	ctx context.Context, id domain.InvocationID,
) (domain.ExportRejection, error) {
	var (
		invocationID string
		admissionID  string
		recordedAt   string
		body         []byte
	)
	err := tx.tx.QueryRowContext(ctx, getExportRejectionSQL, id).
		Scan(&invocationID, &admissionID, &recordedAt, &body)
	if err != nil {
		return domain.ExportRejection{}, fmt.Errorf(
			"get export rejection %q: %w", id, notFoundOr(err))
	}
	rejection, err := decode[domain.ExportRejection](body)
	if err != nil {
		return domain.ExportRejection{}, fmt.Errorf("get export rejection %q: %w", id, err)
	}
	if rejection.InvocationID != id || invocationID != string(rejection.InvocationID) ||
		admissionID != string(rejection.AdmissionID) ||
		!timeColumnEqual(recordedAt, rejection.RecordedAt) {
		return domain.ExportRejection{}, fmt.Errorf(
			"get export rejection %q: %w", id, errRowInconsistent)
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err != nil {
		return domain.ExportRejection{}, fmt.Errorf("get export rejection %q: %w", id, err)
	}
	if err := domain.ValidateExportRejectionBinding(admission, rejection); err != nil {
		return domain.ExportRejection{}, fmt.Errorf("get export rejection %q: %w", id, err)
	}
	return rejection, nil
}
