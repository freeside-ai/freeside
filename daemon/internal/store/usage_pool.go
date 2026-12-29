package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordUsagePoolSQL = `
INSERT INTO usage_pools (id, provider, recorded_at, body)
VALUES (?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    recorded_at = excluded.recorded_at,
    body        = excluded.body`
	getUsagePoolSQL      = `SELECT body FROM usage_pools WHERE id = ?`
	listUsagePoolIDsSQL  = `SELECT id FROM usage_pools ORDER BY id`
	reviewSlotSettledSQL = `
SELECT EXISTS (SELECT 1 FROM review_records WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM review_failures WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM shadow_review_records WHERE invocation_id = ?1)
    OR EXISTS (SELECT 1 FROM review_slot_releases WHERE invocation_id = ?1)`
	releaseReviewSlotSQL = `
INSERT INTO review_slot_releases (invocation_id, released_at)
SELECT invocation_id, ? FROM review_admissions WHERE invocation_id = ?
ON CONFLICT (invocation_id) DO NOTHING`
	reviewSlotReleasedSQL     = `SELECT EXISTS (SELECT 1 FROM review_slot_releases WHERE invocation_id = ?)`
	reviewOutcomeExistsSQL    = `SELECT EXISTS (SELECT 1 FROM codex_review_outcomes WHERE invocation_id = ?)`
	listOpenHandoffHoldersSQL = `
SELECT COALESCE(lease_holder, read_hold_holder)
FROM handoff_journal_records
WHERE outcome IS NULL AND COALESCE(lease_holder, read_hold_holder) IS NOT NULL`
)

type usagePoolRecord struct {
	Pool       domain.UsagePool `json:"pool"`
	RecordedAt time.Time        `json:"recorded_at"`
}

func (r usagePoolRecord) Validate() error {
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("usage pool %q recorded_at: %w", r.Pool.ID, domain.ErrMissingTimestamp)
	}
	return r.Pool.Validate()
}

func (tx *WriteTx) RecordUsagePool(ctx context.Context, pool domain.UsagePool, recordedAt time.Time) error {
	if recordedAt.IsZero() {
		return fmt.Errorf("record usage pool %q: zero recorded_at", pool.ID)
	}
	if err := pool.Validate(); err != nil {
		return fmt.Errorf("record usage pool %q: %w", pool.ID, err)
	}
	body, err := encode(usagePoolRecord{Pool: pool, RecordedAt: recordedAt.UTC()})
	if err != nil {
		return fmt.Errorf("record usage pool %q: %w", pool.ID, err)
	}
	stored, storedAt, err := tx.getUsagePoolRecord(ctx, pool.ID)
	switch {
	case err == nil:
		if err := domain.ValidateUsagePoolTransition(stored, pool); err != nil {
			return fmt.Errorf("record usage pool %q: %w", pool.ID, mapTransition(err))
		}
		if recordedAt.Before(storedAt) || (recordedAt.Equal(storedAt) && stored != pool) {
			return fmt.Errorf("record usage pool %q: revision stamped %s, stored revision is %s: %w",
				pool.ID, formatTime(recordedAt), formatTime(storedAt), ErrStaleWrite)
		}
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("record usage pool %q: %w", pool.ID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordUsagePoolSQL, pool.ID, string(pool.Provider),
		formatTime(recordedAt), body); err != nil {
		return fmt.Errorf("record usage pool %q: %w", pool.ID, err)
	}
	return nil
}

func (tx *WriteTx) settleIdentityUsagePool(
	ctx context.Context, previous *domain.AuthIdentity, identity domain.AuthIdentity, recordedAt time.Time,
) error {
	target := identity.EffectiveUsagePool()
	limit, calls := domain.UnlimitedLaunches, 1
	if previous != nil {
		from := previous.EffectiveUsagePool()
		if from == target {
			return nil
		}
		if err := tx.deletePoolUsageObservation(ctx, from); err != nil {
			return err
		}
		left, err := tx.GetUsagePool(ctx, from)
		if err != nil {
			return err
		}
		limit, calls = left.MaxParallelExecutions, left.MaxCallsPerSite
	}
	current, err := tx.GetUsagePool(ctx, target)
	switch {
	case errors.Is(err, ErrNotFound):
		return tx.RecordUsagePool(ctx, domain.UsagePool{
			ID: target, Provider: identity.Provider, MaxParallelExecutions: limit, MaxCallsPerSite: calls,
		}, recordedAt)
	case err != nil:
		return err
	case current.Provider != identity.Provider:
		return fmt.Errorf("usage pool %q belongs to provider %q, identity is %q: %w",
			target, current.Provider, identity.Provider, domain.ErrImmutableTransition)
	case previous == nil:
		return nil
	}
	limit = domain.RestrictiveLaunchLimit(current.MaxParallelExecutions, limit)
	calls = min(current.MaxCallsPerSite, calls)
	if current.MaxParallelExecutions == limit && current.MaxCallsPerSite == calls {
		return nil
	}
	current.MaxParallelExecutions, current.MaxCallsPerSite = limit, calls
	return tx.RecordUsagePool(ctx, current, recordedAt)
}

func (tx *ReadTx) GetUsagePool(ctx context.Context, id domain.UsagePoolID) (domain.UsagePool, error) {
	pool, _, err := tx.getUsagePoolRecord(ctx, id)
	return pool, err
}

func (tx *ReadTx) getUsagePoolRecord(
	ctx context.Context, id domain.UsagePoolID,
) (domain.UsagePool, time.Time, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, getUsagePoolSQL, id).Scan(&body)
	if err != nil {
		return domain.UsagePool{}, time.Time{}, fmt.Errorf("get usage pool %q: %w", id, notFoundOr(err))
	}
	record, err := decode[usagePoolRecord](body)
	if err != nil {
		return domain.UsagePool{}, time.Time{}, fmt.Errorf("get usage pool %q: %w", id, err)
	}
	return record.Pool, record.RecordedAt, nil
}

func (tx *ReadTx) ListUsagePools(ctx context.Context) ([]domain.UsagePool, error) {
	ids, err := queryIDs[domain.UsagePoolID](ctx, tx, listUsagePoolIDsSQL)
	if err != nil {
		return nil, fmt.Errorf("list usage pools: %w", err)
	}
	pools := make([]domain.UsagePool, 0, len(ids))
	for _, id := range ids {
		pool, err := tx.GetUsagePool(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("list usage pools: %w", err)
		}
		pools = append(pools, pool)
	}
	return pools, nil
}

func (tx *ReadTx) ActiveUsagePoolSlotCount(ctx context.Context, id domain.UsagePoolID) (int, error) {
	if _, err := tx.GetUsagePool(ctx, id); err != nil {
		return 0, fmt.Errorf("count active launches on usage pool %q: %w", id, err)
	}
	return tx.activeUsagePoolSlots(ctx, id, "")
}

func (tx *ReadTx) RequireUsagePoolCapacity(ctx context.Context, admission domain.ExecutionAdmission) error {
	if admission.AuthIdentityID == nil {
		return nil
	}
	return tx.requireUsagePoolSlot(ctx, *admission.AuthIdentityID, admission.InvocationID)
}

func (tx *ReadTx) RequireReviewUsagePoolCapacity(ctx context.Context, admission domain.ReviewAdmission) error {
	return tx.requireUsagePoolSlot(ctx, admission.AuthIdentityID, admission.InvocationID)
}

func (tx *ReadTx) requireUsagePoolSlot(
	ctx context.Context, identityID domain.AuthIdentityID, invocation domain.InvocationID,
) error {
	identity, err := tx.GetAuthIdentity(ctx, identityID)
	if err != nil {
		return fmt.Errorf("load auth identity %q usage pool: %w", identityID, err)
	}
	pool, err := tx.GetUsagePool(ctx, identity.EffectiveUsagePool())
	if err != nil {
		return fmt.Errorf("load auth identity %q usage pool: %w", identityID, err)
	}
	active, err := tx.activeUsagePoolSlots(ctx, pool.ID, invocation)
	if err != nil {
		return err
	}
	if pool.LaunchesExhausted(active) {
		return &domain.UsagePoolExhaustedError{
			Pool: pool.ID, Active: active, Limit: pool.MaxParallelExecutions,
		}
	}
	return nil
}

func (tx *ReadTx) activeUsagePoolSlots(
	ctx context.Context, id domain.UsagePoolID, exclude domain.InvocationID,
) (int, error) {
	executions, err := tx.executionSlotHolders(ctx, exclude)
	if err != nil {
		return 0, fmt.Errorf("count active launches on usage pool %q: %w", id, err)
	}
	reviews, err := tx.reviewSlotHolders(ctx, exclude)
	if err != nil {
		return 0, fmt.Errorf("count active launches on usage pool %q: %w", id, err)
	}
	pools := make(map[domain.AuthIdentityID]domain.UsagePoolID)
	count := 0
	for _, holder := range append(executions, reviews...) {
		pool, known := pools[holder]
		if !known {
			identity, err := tx.GetAuthIdentity(ctx, holder)
			if err != nil {
				return 0, fmt.Errorf("count active launches on usage pool %q: %w", id, err)
			}
			pool = identity.EffectiveUsagePool()
			pools[holder] = pool
		}
		if pool == id {
			count++
		}
	}
	return count, nil
}

func (tx *ReadTx) executionSlotHolders(
	ctx context.Context, exclude domain.InvocationID,
) ([]domain.AuthIdentityID, error) {
	held, err := tx.executionSlotsHeld(ctx, exclude)
	if err != nil {
		return nil, err
	}
	var holders []domain.AuthIdentityID
	for _, id := range held {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
		if err != nil {
			return nil, err
		}
		if admission.AuthIdentityID != nil {
			holders = append(holders, *admission.AuthIdentityID)
		}
	}
	return holders, nil
}

func (tx *ReadTx) executionSlotsHeld(
	ctx context.Context, exclude domain.InvocationID,
) ([]domain.InvocationID, error) {
	candidates, err := queryIDs[domain.InvocationID](ctx, tx, listSlotCandidateExecutionsSQL, exclude)
	if err != nil {
		return nil, fmt.Errorf("list slot-holding executions: %w", err)
	}
	open, err := queryIDs[domain.InvocationID](ctx, tx, listOpenHandoffHoldersSQL)
	if err != nil {
		return nil, fmt.Errorf("list open handoffs: %w", err)
	}
	var held []domain.InvocationID
	for _, id := range candidates {
		terminal, err := tx.executionTerminal(ctx, id)
		if err != nil {
			return nil, err
		}
		if terminal && !slices.Contains(open, id) {
			continue
		}
		held = append(held, id)
	}
	return held, nil
}

func (tx *ReadTx) executionTerminal(ctx context.Context, id domain.InvocationID) (bool, error) {
	if _, err := tx.GetExecutionExportRecord(ctx, id); err == nil {
		return true, nil
	} else if !errors.Is(err, ErrNotFound) {
		return false, fmt.Errorf("validate execution export %q: %w", id, err)
	}
	if _, err := tx.GetExecutionOutcomeRecord(ctx, id); err == nil {
		return true, nil
	} else if !errors.Is(err, ErrNotFound) {
		return false, fmt.Errorf("validate execution outcome %q: %w", id, err)
	}
	return false, nil
}

func (tx *ReadTx) reviewSlotHolders(
	ctx context.Context, exclude domain.InvocationID,
) ([]domain.AuthIdentityID, error) {
	ids, err := queryIDs[domain.InvocationID](ctx, tx,
		`SELECT invocation_id FROM review_admissions WHERE invocation_id <> ?`, exclude)
	if err != nil {
		return nil, fmt.Errorf("list review admissions: %w", err)
	}
	var holders []domain.AuthIdentityID
	review, err := tx.ActiveJudgmentReview(ctx)
	if err != nil {
		return nil, err
	}
	if review.ID != "" && review.ID != exclude {
		holders = append(holders, review.Reviewer)
	}
	for _, id := range ids {
		held, err := tx.reviewSlotHeld(ctx, id)
		if err != nil {
			return nil, err
		}
		if !held {
			continue
		}
		admission, err := tx.GetReviewAdmission(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("review admission %q: %w", id, err)
		}
		holders = append(holders, admission.AuthIdentityID)
	}
	return holders, nil
}

func (tx *ReadTx) reviewSlotHeld(ctx context.Context, id domain.InvocationID) (bool, error) {
	ended, launched, err := tx.reviewLaunchState(ctx, id)
	if err != nil {
		return false, fmt.Errorf("review launch %q: %w", id, err)
	}
	if ended {
		return false, nil
	}
	if launched {
		return true, nil
	}
	var settled bool
	if err := tx.tx.QueryRowContext(ctx, reviewSlotSettledSQL, id).Scan(&settled); err != nil {
		return false, fmt.Errorf("review admission %q: %w", id, err)
	}
	if settled {
		return false, nil
	}
	admission, err := tx.GetReviewAdmission(ctx, id)
	if err != nil {
		return false, fmt.Errorf("review admission %q: %w", id, err)
	}
	return tx.reviewRunCanLaunch(ctx, admission.RunID)
}

func (tx *ReadTx) reviewLaunchState(ctx context.Context, id domain.InvocationID) (ended, launched bool, err error) {
	intent, err := tx.GetCodexReviewIntent(ctx, string(id))
	opened := err == nil
	switch {
	case opened:
		if err := verifyReviewIntent(intent); err != nil {
			return false, false, err
		}
	case !errors.Is(err, ErrNotFound):
		return false, false, err
	}
	if opened && intent.State == "closed" {
		var recorded bool
		if err := tx.tx.QueryRowContext(ctx, reviewOutcomeExistsSQL, id).Scan(&recorded); err != nil {
			return false, false, err
		}
		return recorded, false, nil
	}
	outcome, err := tx.GetCodexReviewOutcome(ctx, string(id))
	switch {
	case err == nil:
		if err := verifyReviewOutcome(outcome); err != nil {
			return false, false, err
		}
		if outcome.State == "ready" {
			return true, false, nil
		}
	case !errors.Is(err, ErrNotFound):
		return false, false, err
	}
	if opened {
		return false, true, nil
	}
	requested, err := tx.cordonedReviewRequested(ctx, id)
	return false, requested, err
}

func verifyReviewIntent(record CodexReviewOpaqueRecord) error {
	var body struct {
		RunID string `json:"run_id"`
		State string `json:"state"`
	}
	if record.BodyDigest != codexReviewStateBodyDigest(record.State, record.Body) ||
		json.Unmarshal(record.Body, &body) != nil ||
		body.RunID != record.Key || body.State != record.State {
		return errRowInconsistent
	}
	return nil
}

func verifyReviewOutcome(record CodexReviewOpaqueRecord) error {
	var body struct {
		InvocationID string `json:"invocation_id"`
	}
	if record.BodyDigest != codexReviewStateBodyDigest(record.State, record.Body) ||
		json.Unmarshal(record.Body, &body) != nil || body.InvocationID != record.Key {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) reviewRunCanLaunch(ctx context.Context, runID domain.RunID) (bool, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return false, err
	}
	if run.TaskID == "" {
		return false, nil
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return false, err
	}
	if task.Cancellation != nil {
		return false, nil
	}
	if err := tx.RequireRunWorkflowOpen(ctx, runID); errors.Is(err, ErrTaskWorkflowClosed) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

func (tx *ReadTx) ReviewSlotReleased(ctx context.Context, id domain.InvocationID) (bool, error) {
	var released bool
	if err := tx.tx.QueryRowContext(ctx, reviewSlotReleasedSQL, id).Scan(&released); err != nil {
		return false, fmt.Errorf("review slot release %q: %w", id, err)
	}
	return released, nil
}

func (tx *InternalTx) ReleaseReviewSlot(ctx context.Context, id domain.InvocationID, at time.Time) error {
	if _, err := tx.tx.ExecContext(ctx, releaseReviewSlotSQL, formatTime(at), id); err != nil {
		return fmt.Errorf("release review slot %q: %w", id, err)
	}
	return nil
}

func (tx *WriteTx) SetUsagePoolLimits(
	ctx context.Context, id domain.UsagePoolID, launches, calls *int, at time.Time,
) (domain.PoolLimitResult, error) {
	if !domain.ValidPoolLimits(launches, calls) {
		return domain.PoolLimitResult{}, domain.ErrNonPositive
	}
	pool, err := tx.GetUsagePool(ctx, id)
	if err != nil {
		return domain.PoolLimitResult{}, err
	}
	updated := pool
	if launches != nil {
		updated.MaxParallelExecutions = *launches
	}
	if calls != nil {
		updated.MaxCallsPerSite = *calls
	}
	result := domain.PoolLimitResult{
		Pool:                          id,
		PreviousMaxParallelExecutions: pool.MaxParallelExecutions,
		MaxParallelExecutions:         updated.MaxParallelExecutions,
		PreviousMaxCallsPerSite:       pool.MaxCallsPerSite,
		MaxCallsPerSite:               updated.MaxCallsPerSite,
		Recorded:                      updated != pool,
	}
	if result.Recorded {
		err = tx.RecordUsagePool(ctx, updated, at)
	}
	return result, err
}
