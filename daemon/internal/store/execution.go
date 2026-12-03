package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// ErrRepositoryUntrusted is returned when an admission that must run against a
// trusted repository names one with no approved trust profile to bind its
// canonical numeric identity. It is deliberately distinct from ErrNotFound:
// the admission row exists and was refused, which is not the same as having no
// record.
var ErrRepositoryUntrusted = errors.New("admission names a repository with no approved trust profile")

// The durable execution record (plan §5.3, §5.7): what admitted one stage
// attempt, and what that attempt exported. Both are write-once and
// daemon-internal, so the writes live on InternalTx with non-Put names (the
// #38 invariant) and rows carry no entity_version/as_of_revision. The engine
// records an admission inside the same Write that appends its attempt, which
// InternalTx being embedded in WriteTx makes possible: an attempt with no
// audited class, or an admission for an attempt that was never appended, is
// exactly what a split would leave behind after a crash.
//
// Two boundaries protect these rows, and they answer different questions. The
// record is self-certifying, so decode rejects a body whose fields no longer
// resolve to its content address; that catches partial corruption and any
// edit that did not recompute the digest, not an actor with full write access
// to the database, who could recompute it. The re-gate is the half that keeps
// meaning: a snapshot admitted under an older, weaker floor stops reading as
// admissible the moment policy raises it, while historical waiver-bearing
// records remain readable only after the encrypted backup gate passes.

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
	// Ordered by rowid (insertion order), never by the RFC3339Nano admitted_at
	// column: trailing zeros are trimmed, so sub-second instants misorder
	// lexicographically.
	listRunExecutionAdmissionsSQL = `
SELECT invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
       agent_digest, enrollment_id, enrollment_generation, admitted_at, body
FROM execution_admissions WHERE run_id = ? ORDER BY rowid`
	listExecutionAdmissionsSQL = `
SELECT invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
       agent_digest, enrollment_id, enrollment_generation, admitted_at, body
FROM execution_admissions ORDER BY rowid`
	// The indexed auth_identity_id deliberately plays no part: the count
	// attributes each admission by its authenticated body (#731).
	listSlotCandidateExecutionsSQL = `
SELECT admission.invocation_id
FROM execution_admissions AS admission
JOIN outbox AS dispatch
    ON dispatch.idempotency_key = admission.invocation_id
WHERE admission.invocation_id <> ?
  AND dispatch.status IN ('dispatching', 'dispatched')`

	// Run, stage, and attempt are unchanged by a supersession, so only the
	// columns a fresh admission can change are set. Matching the stored id
	// keeps the update from landing on a row another writer replaced.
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
	// Every table whose rows cite an admission's id, which a supersession
	// would orphan, and each of which the attempt writes only once it ran.
	executionAttemptStartedSQL = `
SELECT EXISTS (SELECT 1 FROM execution_exports WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM execution_outcomes WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM export_rejections WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM current_import_starts WHERE invocation_id = ?1)`

	// A run's admissions by insertion order, without decoding one: asking
	// whether an attempt ended must not depend on re-gating its admission.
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

// RecordExecutionAdmission persists the spawn-time record for one attempt. It
// re-gates the record against current policy before writing, so an admission
// the running daemon would not grant cannot be recorded as though it had, and
// it cross-checks the attempt against the run aggregate in the same
// transaction: an admission is a claim about an attempt, and a claim about an
// attempt the run does not carry is refused.
//
// The attempt cross-check is a write-time check only. A run's stages and
// attempts are append-only (domain.ValidateRunTransition), so an attempt that
// existed when the admission was recorded cannot later stop existing; a
// read-time repeat would cost a run read per row and rule out nothing.
//
// Write-once: a byte-identical replay converges on the stored row, and a
// second admission of the same invocation with different content fails with
// ErrImmutableConflict. The one exception is
// SupersedeUnstartedExecutionAdmission, which replaces an unattended
// admission whose driver never started once its backend configuration has
// changed.
//
// It also registers the run's project against the admission's base repository
// in the same transaction (issue #1535), so a run with a recorded admission
// always has a projects row bound to that repository. The base is the
// daemon's own configured repository, never task text; for unattended work
// the gates above also re-check it against the trusted profile. Every task's
// first admission is its specification stage, so the row exists before the
// specification can be approved, whichever path submitted the task. A
// project already bound to a different repository id fails the admission with
// ErrImmutableConflict; a new admission under a renamed repository (same id)
// moves the row to the new name (#1537).
func (tx *WriteTx) RecordExecutionAdmission(ctx context.Context, admission domain.ExecutionAdmission) error {
	_, err := tx.RecordExecutionAdmissionReserving(ctx, OfferAdmission(admission), nil)
	return err
}

// RecordExecutionAdmissionReserving is RecordExecutionAdmission under a
// memory budget, for an admission offered on one or more hosts: it records
// the offer placeAdmission chooses and returns it. A byte-identical replay of
// any offer converges on the stored row and keeps its recorded host, with no
// new choice. Every gate runs on the chosen offer. A new admission that takes
// a usage-pool slot also reserves memory, gated right after the pool so a
// launch waiting on its slot never joins the memory order, and before the
// dispatch reservation, which would already count as holding. A nil memory
// reserves nothing.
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
		// Register on the replay path too, so a replay heals a store that
		// recorded the admission before this write existed. The replayed base
		// may name the repository from before a rename (#1537), so it
		// verifies the repository id without renaming the row back.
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
	// The observation milestone rides only the inserting transaction so every
	// lane records it atomically with the fact; it is projection, not
	// authority (issue #394), its instant is the admission's own, and a
	// byte-identical replay against a pre-0024 database must not backfill it
	// (the migration's no-backfill rule).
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

// requireAdmissionGates runs the gates every admission write runs, a replay
// included, and returns the run the admission's attempt belongs to.
func (tx *WriteTx) requireAdmissionGates(
	ctx context.Context, admission domain.ExecutionAdmission,
) (domain.Run, error) {
	if err := tx.gateAdmission(ctx, admission); err != nil {
		return domain.Run{}, err
	}
	// The operating-state half runs only here and at dispatch, not in
	// scanExecutionAdmission's re-gate: an operator stop or a blocking item
	// closes new unattended operation without making recorded history
	// unreadable (RequireUnattendedAdmissible).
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

// requireNewAdmissionGates runs the gates only a new record runs, never an
// exact replay, after requireAdmissionGates, on the placed admission.
func (tx *WriteTx) requireNewAdmissionGates(
	ctx context.Context, run domain.Run, placement cordonedPlacement, memory *MemoryReservation,
) error {
	admission := placement.admission
	// The credential-integrity half of §5.4 admission rule 4 runs only on
	// this new-record path, never in scanExecutionAdmission's re-gate
	// (RequireGenerationUnmarked): a generation the probe marked admits
	// nothing new, while an exact replay and every recorded
	// admission stay readable. The stored mark rows are read here, in the
	// admitting transaction, because the admission carries no unmarked claim
	// to trust. A legacy admission names no generation and is unaffected.
	if binding := admission.AgentBinding; binding != nil {
		if err := tx.RequireGenerationUnmarked(ctx, binding.EnrollmentID, binding.EnrollmentGeneration); err != nil {
			return err
		}
	}
	// A new admission carries the daemon's current configured name, so it
	// follows a rename; a rebinding to another repository id fails here,
	// before any work is admitted.
	if err := tx.registerAdmittedProject(ctx, run.ProjectID, admission.Base, true); err != nil {
		return err
	}
	if err := tx.RequireUsagePoolCapacity(ctx, admission); err != nil {
		return err
	}
	if err := tx.requireCordonedPlace(ctx, placement); err != nil {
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

// admissionColumns is the extracted columns of an admission row: the nullable
// ones, and the host, which is never null because an admission without one
// reads as the daemon's host. The store derives them from the body on every
// write and reads none of them back as authority.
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

// reserveAdmittedDispatch takes a credentialed admission's dispatch
// reservation in the admitting transaction, so its pool slot is held from
// the admission until its driver starts or refuses it.
func (tx *WriteTx) reserveAdmittedDispatch(ctx context.Context, admission domain.ExecutionAdmission) error {
	if admission.AuthIdentityID == nil {
		return nil
	}
	if err := tx.MarkOutboxDispatching(ctx, string(admission.InvocationID)); err != nil {
		return fmt.Errorf("reserve execution dispatch %q: %w", admission.InvocationID, err)
	}
	return nil
}

// ErrAdmissionNotSupersedable refuses a supersession whose stored admission
// is not an unstarted unattended admission the fresh one may replace.
var ErrAdmissionNotSupersedable = errors.New("execution admission cannot be superseded")

// SupersedeUnstartedExecutionAdmission replaces stale, the stored unattended
// admission of an attempt the driver never started, with fresh, the offer
// placeAdmission chooses among admissions of the same attempt under another
// backend configuration (issue #3433), and returns fresh. It is the one
// exception to the admission's write-once rule. Without it, an
// attempt admitted under configuration A and still waiting when the daemon
// moved to B could never start: the start authority refuses A in a process
// that yields B, and a recorded attempt replays only its stored admission.
//
// It refuses with ErrAdmissionNotSupersedable, writing nothing, unless the
// stored row is exactly stale, both are unattended, fresh names the same
// invocation, run, stage, attempt, and base, the two differ in their host or
// the configuration they bind, and the invocation has no export, outcome, export
// rejection, or import start: any of those means the attempt ran. Proving
// the driver holds no intent for the invocation is the caller's half,
// because only the driver knows. fresh then passes every gate a new
// admission passes, and a refusal there leaves stale in place.
//
// The row is updated in place, so its rowid, and with it the run's
// admission order (runBase's legacy fallback reads the first), stays put;
// stale moves to superseded_execution_admissions. The run's
// invocation_admitted milestone stays the first admission's, because a run
// records one per invocation. A credentialed fresh admission takes the
// dispatch reservation a new admission takes.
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
	// Every offer shares the fields checked before placement, so they are
	// checked on the first.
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
		return refuse("both admissions bind configuration %s on host %s", stale.BackendConfigurationDigest, stale.Host())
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

// ListSupersededExecutionAdmissions returns the admissions superseded for
// one invocation, oldest first. It is history: nothing starts from them.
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

// ExecutionAttempt names one admitted attempt of a run.
type ExecutionAttempt struct {
	InvocationID domain.InvocationID
	StageID      domain.StageID
}

// OpenRunExecutionAttempts returns the run's admitted attempts that recorded
// neither an export nor an outcome. Unlike the identity count, it keeps an
// attempt whose dispatch went back to pending after a driver refusal: that
// invocation replays under the admission it already holds.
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

// LookupExecutionAdmission reconstructs one attempt's admission and reports
// separately whether a row exists at all.
//
// The separation is the point. A caller deciding "does this attempt have an
// audited class?" must not learn the answer by classifying an error, because
// the gate itself can fail with a not-found (an unattended admission whose
// trusted profile is gone), and reading that as "no record" would accept work whose
// reconstruction had explicitly failed closed. Here absence is a boolean and
// every error is a failure.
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

// GetExecutionAdmission reconstructs one attempt's admission, reporting a
// missing row as ErrNotFound. Callers that must distinguish an absent record
// from a refused one use LookupExecutionAdmission instead.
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

// getExecutionAdmissionForWrite loads an admission for a boundary that accepts
// new caller-supplied state. Review-configuration recovery makes one parked
// admission reconstructible, but cannot authorize a new record derived from
// that superseded profile.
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

// GetExecutionAdmissionRecord authenticates the immutable recorded admission
// without re-applying mutable current admission policy. It is for terminal
// history, backup closure, and the usage pool count, which needs only who holds
// a slot; any path that may still start, recover, or accept work must use
// GetExecutionAdmission.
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

// ListRunExecutionAdmissions reconstructs every admission recorded for a run,
// in insertion order. It reuses the same reconstruction function as the
// single-record Get, so the re-gate cannot be missed on one path.
func (tx *ReadTx) ListRunExecutionAdmissions(ctx context.Context, runID domain.RunID) ([]domain.ExecutionAdmission, error) {
	return tx.listRunExecutionAdmissions(ctx, runID, true)
}

// ListRunExecutionAdmissionRecords returns immutable admission history without
// re-applying current policy. Presentation and audit projections use it so a
// later floor or trust-profile change cannot erase the fact that an invocation
// was admitted and may have incurred cost.
func (tx *ReadTx) ListRunExecutionAdmissionRecords(
	ctx context.Context, runID domain.RunID,
) ([]domain.ExecutionAdmission, error) {
	rows, err := tx.tx.QueryContext(ctx, listExecutionAdmissionsSQL)
	if err != nil {
		return nil, fmt.Errorf("list execution admission records for run %q: %w", runID, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err below reports any deferred-close failure
	var admissions []domain.ExecutionAdmission
	for rows.Next() {
		admission, err := scanExecutionAdmissionRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("list execution admission records for run %q: %w", runID, err)
		}
		if admission.RunID == runID {
			admissions = append(admissions, admission)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list execution admission records for run %q: %w", runID, err)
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

// scanExecutionAdmission is the single reconstruction path (see scanner):
// scan, decode, cross-check the extracted columns against the body, and
// re-run the admission gate. Both the Get and the List go through it.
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

// scanExecutionAdmissionRecord authenticates the durable record without
// applying current admission policy. Backup closure uses this narrower
// reconstruction because retired or currently refused admissions still name
// blobs a restore must preserve.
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

// agentBindingColumnsEqual reports whether the extracted nullable agent
// columns agree with the decoded body's binding: all absent on a legacy
// admission, or all present and matching on a v4 one. Without this the
// enrollment foreign key would be decorative, since reconstruction would take
// the body's word for a binding no trusted row backs.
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

// authIdentityColumnEqual reports whether the extracted nullable column names
// the same identity as the decoded body: both absent, or both the same id.
// Without this the foreign key is decorative, since reconstruction would take
// the body's word for an identity binding no trusted row backs.
func authIdentityColumnEqual(column sql.NullString, want *domain.AuthIdentityID) bool {
	if !column.Valid || want == nil {
		return !column.Valid && want == nil
	}
	return column.String == string(*want)
}

// evidenceDigestColumnEqual reports whether the extracted nullable column
// names the same evidence manifest as the decoded body: both absent, or both
// the same digest.
func evidenceDigestColumnEqual(column sql.NullString, want *domain.Digest) bool {
	if !column.Valid || want == nil {
		return !column.Valid && want == nil
	}
	return column.String == string(*want)
}

// gateAdmission re-runs the trusted admission gate against the policy this
// transaction carries: the checks that define what the record means under
// current policy, so they hold on every reconstruction path. §5.7's
// operating-state conditions — no operator stop in force, no blocking
// system_health item — are deliberately not here but in
// RequireUnattendedAdmissible, which runs when an admission is recorded and
// when a stored one dispatches: they are preconditions on new unattended
// operation, and re-running them at reconstruction would make recorded
// history unreadable the moment an operator stops. This gate is the store's
// enforcement of the half the record cannot check for itself, and it fails
// closed: an unconfigured floor admits nothing, exactly as a nil
// approved-recipe set approves nothing.
//
// A historical record carrying the retired §5.7 waiver still gets one
// identity check: the repository identity the record names must match the one
// the repository's approved trust profile carries. That profile is
// human-approved state the record cannot write, so the name-to-id pair stops
// being self-asserted and the legacy field cannot validate its own target.
func (tx *ReadTx) gateAdmission(ctx context.Context, admission domain.ExecutionAdmission) error {
	return tx.gateAdmissionWithReviewConfigurationRecovery(ctx, admission, false)
}

// gateReconstructedAdmission re-gates a durable admission read. A command-backed
// review-configuration recovery is authority to reconstruct the parked run
// under its superseded profile, but it does not relax the gate for a new
// caller-supplied admission.
func (tx *ReadTx) gateReconstructedAdmission(
	ctx context.Context, admission domain.ExecutionAdmission,
) error {
	return tx.gateAdmissionWithReviewConfigurationRecovery(ctx, admission, true)
}

// gateTaskLineSelection resolves the task line an admission cites as the
// selection that chose its agent. The binding's own validation checks only
// that the id is a well-formed digest, which a caller can supply for a line
// that was never recorded; here it must resolve to a recorded line of the
// admission run's task. The lineup has no record to resolve, and a card's
// resolves in gateCardSelection. It serves execution and review admissions
// alike, and returns the line it resolved, or a zero line when the binding
// cites none.
func (tx *ReadTx) gateTaskLineSelection(
	ctx context.Context, invocationID domain.InvocationID, runID domain.RunID, binding domain.AdmissionAgentBinding,
) (domain.TaskLine, error) {
	if binding.SelectionSource != domain.AgentSelectionSourceTaskLine {
		return domain.TaskLine{}, nil
	}
	line, err := tx.GetTaskLine(ctx, binding.SelectionRecordID)
	if errors.Is(err, ErrNotFound) {
		// Not reported as ErrNotFound: the admission row is present and was
		// refused, and a caller asking whether a record exists must not read
		// this as none.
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

// gateCardSelection resolves the alternate-agent record an admission cites as
// the card that chose its agent, as gateTaskLineSelection does a line: it
// must be a recorded retry of the admission run's task that answered a card,
// since a parked task's move is cited by the lines it set, never by an
// admission. The caller binds the record to the attempt or role it admits.
// It returns a zero record when the binding cites no card.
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

// TrustedProfile returns the trust profile active for repo under the rule
// every unattended admission is gated by: a human-approved profile must be
// active for repo, and it must name repositoryID. The admission gate and the
// project readiness check both read it, so the two cannot disagree. No
// approved profile is ErrRepositoryUntrusted, deliberately not ErrNotFound:
// a caller asking "is there a record?" must not read the refusal as "there
// is none". A profile for another repository is
// domain.ErrRepositoryIdentityMismatch.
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
	// Unattended admissions must be anchored to a human-approved profile
	// because §5.7 lists one among their required conformance. The record's own
	// name-and-number pair is caller-supplied, so the profile is what makes it
	// evidence rather than an assertion. Historical waiver-bearing records
	// remain a subset of this class.
	// An admission naming a provider identity is only as good as that
	// identity's declaration: the foreign key proves a row exists, not that it
	// reconstructs. Reading it here means a record whose identity has a
	// malformed body fails closed, rather than a replay dispatching under
	// credential state whose concurrency, refresh, and snapshot declaration
	// could not be read back.
	if admission.AuthIdentityID != nil {
		if _, err := tx.GetAuthIdentity(ctx, *admission.AuthIdentityID); err != nil {
			return fmt.Errorf("admission %q names auth identity %q: %w",
				admission.InvocationID, *admission.AuthIdentityID, err)
		}
	}
	// A v4 admission's enrollment leg is re-gated here: the enrollment and the
	// exact generation it mounted must still reconstruct (through their own
	// account-binding and expiry-per-method gates), the enrollment must belong
	// to the admitted identity, and the recorded credential mode and store
	// manifest must agree with those records. A legacy admission (nil binding)
	// deliberately gets none of this: the §5.4 permanent legacy rule keeps its
	// admitted identity and credential mode and never resolves it against
	// current configuration.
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
		// An admission still requires a digest (#3947 decides how a CLI-held
		// generation is admitted), so a generation with none refuses.
		if generation.StoreManifestDigest == nil || *generation.StoreManifestDigest != binding.StoreManifestDigest {
			return fmt.Errorf("admission %q store manifest %q, generation records %s: %w",
				admission.InvocationID, binding.StoreManifestDigest, digestOrNone(generation.StoreManifestDigest),
				domain.ErrAdmissionDerivationMismatch)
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
		// A card chooses the agent for the one attempt that cites it.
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
	// The repository id survives a revision, so it cannot answer "was this
	// admitted under the profile that is approved now". The digest can: an
	// operator who activates a revised profile expects it to bind in-flight
	// work, not just the next run.
	if admission.TrustProfileDigest == nil || *admission.TrustProfileDigest != profile.ProfileDigest {
		// A review-configuration adoption authorizes the run, not merely the
		// parked review invocation that carries its decision. The transition's
		// full authority is re-derived on every read, including that its
		// superseding revision is still latest and changes only reviewer
		// configuration. Accept exactly that one recorded hop for admissions
		// the run minted under its superseded revision. Launch currency remains
		// an engine concern because only the engine knows the daemon's effective
		// reviewer-configuration digest.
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

// requireRecordedAttempt checks that the run carries the exact attempt the
// admission claims, returning the run it read. It reads the run in the
// writer's own transaction, so a concurrent writer cannot append the attempt
// after this passed.
func (tx *InternalTx) requireRecordedAttempt(
	ctx context.Context, admission domain.ExecutionAdmission,
) (domain.Run, error) {
	run, err := tx.GetRun(ctx, admission.RunID)
	if err != nil {
		return domain.Run{}, err
	}
	// The run's spec and policy digests are fixed at creation, and the record
	// is what the driver is later started from, so an admission that names
	// different ones would point execution at a spec or policy the run is not
	// bound to. They are available right here; take them from the run rather
	// than from the caller's word for them.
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

// requireBoundInputs checks the record's input digest against the invocation's
// own durable binding. The agent invocation record *is* the statement of what
// inputs a turn was given (§5.14), so where one exists it is the authority and
// the admission may not claim different inputs; the digest is recomputed here
// rather than trusted from the caller.
//
// An invocation with no such record is left alone: not every stage kind binds
// its inputs through a conversation prefix or artifact list, and there is
// nothing to compare against for one that does not. This closes substitution
// wherever a durable input binding exists, which today is every dispatched
// invocation.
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

// RecordExecutionExport persists what one admitted attempt handed back. The
// admission is loaded in the same transaction (which re-gates it) and the
// binding is checked against it: an export whose observed base differs from
// the admitted base, or which names another admission, is refused before it
// can let the publication chain bind a head to an admission that never
// produced it.
//
// Write-once: a byte-identical replay converges, and a second, different
// export for one invocation fails with ErrImmutableConflict.
func (tx *WriteTx) RecordExecutionExport(ctx context.Context, export domain.ExecutionExport) error {
	return tx.recordExecutionExport(ctx, export, true)
}

// RecordExecutionExportRecord persists terminal export history against the
// authenticated immutable admission without re-applying mutable admission
// policy. It is the narrow store boundary used by the production workflow
// after it has independently authenticated production ownership and replay;
// callers accepting ordinary attended work use RecordExecutionExport.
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
	// Observation milestone beside the fact, only on the inserting
	// transaction (the no-backfill rule); the instant is the export's own
	// (issue #394).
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

// GetExecutionExport reconstructs one attempt's export record, re-checking
// its binding to the admission it names. The admission read re-gates that
// record too, so a read of an export cannot succeed while the run it belongs
// to is no longer admissible.
func (tx *ReadTx) GetExecutionExport(ctx context.Context, id domain.InvocationID) (domain.ExecutionExport, error) {
	return tx.getExecutionExport(ctx, id, true)
}

// GetExecutionExportRecord authenticates immutable terminal history without
// re-applying mutable current admission policy.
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

// RecordCurrentImportStart persists the trusted marker that a released export
// entered the current-policy import lane. It binds to immutable admission
// history rather than current policy: recording the requirement must remain
// possible even when that very policy will refuse the subsequent import.
//
// Write-once: a byte-identical replay converges, and a marker naming different
// authority for the invocation fails with ErrImmutableConflict.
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

// GetCurrentImportStart reconstructs the current-policy import marker and
// re-checks every extracted column plus its immutable admission binding.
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

// RecordExecutionOutcome persists a trusted non-export terminal outcome.
// The admission binding is checked in the same transaction, and the row is
// write-once so a replay converges while a changed status or summary refuses.
func (tx *WriteTx) RecordExecutionOutcome(
	ctx context.Context, outcome domain.ExecutionOutcome,
) error {
	body, err := encode(outcome)
	if err != nil {
		return fmt.Errorf("record execution outcome %q: %w", outcome.InvocationID, err)
	}
	// A non-export outcome closes an invocation; it does not authorize more
	// work. Bind it to the immutable admission record so policy changing
	// while an attempt runs cannot make failed, canceled, or lost terminal
	// history impossible to persist.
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
	// Observation milestone beside the fact, only on the inserting
	// transaction (the no-backfill rule); the instant is the outcome's own,
	// and only the closed status class crosses into the projection — never
	// the summary text (issue #394).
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

// requireExecutionAuthorityAbsent enforces that completed-export and
// non-export terminal authority stay mutually exclusive. It runs in the same
// write transaction as the eventual insert; SQLite serializes writers, and
// migration triggers repeat the invariant for raw database writes.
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

// GetExecutionOutcome reconstructs a non-export terminal outcome and
// re-checks every extracted column plus its current admission binding.
func (tx *ReadTx) GetExecutionOutcome(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionOutcome, error) {
	return tx.getExecutionOutcome(ctx, id, true)
}

// GetExecutionOutcomeRecord authenticates immutable terminal history without
// re-applying mutable current admission policy.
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
	// decode canonicalizes a failed body stored before causes existed to
	// unknown, the value migration 0104 gave its column.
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

// RecordExportRejection persists the diagnostic per-finding detail of a
// definitively rejected export. It binds to the immutable admission record —
// not current policy — because the record is diagnostic history: re-gating
// current policy could make it unrecordable exactly when an operator needs to
// diagnose the rejection. It is not held mutually exclusive with either
// terminal-authority row: the same rejection also records an
// ExecutionOutcome(failed), and this row is that outcome's finding detail, not
// a competing authority.
//
// Write-once: a byte-identical replay of the same rejection converges, and a
// different body for one invocation fails with ErrImmutableConflict.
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

// GetExportRejection reconstructs a rejection's diagnostic detail, re-checking
// every extracted column against the decoded body and binding it to the
// immutable admission record. It deliberately does not re-apply current
// admission policy: a rejection is terminal diagnostic history and must stay
// readable after the run is no longer admissible.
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
