package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) RestartReadiness(
	ctx context.Context, now time.Time, running map[domain.RestartBlockerKind]int,
) (domain.RestartReadiness, error) {
	readiness, _, err := tx.restartReadiness(ctx, now, running, false)
	return readiness, err
}

func (tx *ReadTx) UpdateRestartReadiness(
	ctx context.Context, now time.Time, running map[domain.RestartBlockerKind]int,
) (domain.RestartReadiness, int, error) {
	return tx.restartReadiness(ctx, now, running, true)
}

func (tx *ReadTx) restartReadiness(
	ctx context.Context, now time.Time, running map[domain.RestartBlockerKind]int, keepRunningCordoned bool,
) (domain.RestartReadiness, int, error) {
	drain, err := tx.UpdateDrainInForce(ctx)
	if err != nil {
		return domain.RestartReadiness{}, 0, fmt.Errorf("restart readiness: %w", err)
	}
	executions, err := tx.executionSlotsHeld(ctx, "")
	if err != nil {
		return domain.RestartReadiness{}, 0, fmt.Errorf("restart readiness: %w", err)
	}
	reviews, err := tx.reviewSlotsHeld(ctx)
	if err != nil {
		return domain.RestartReadiness{}, 0, fmt.Errorf("restart readiness: %w", err)
	}
	counted := make(map[domain.InvocationID]bool, len(executions)+len(reviews))
	launches, kept := 0, 0
	for _, id := range executions {
		counted[id] = true
		if keepRunningCordoned {
			keep, err := tx.runningCordonedLaunch(ctx, id)
			if err != nil {
				return domain.RestartReadiness{}, 0, fmt.Errorf("restart readiness: %w", err)
			}
			if keep {
				kept++
				continue
			}
		}
		launches++
	}
	for _, id := range reviews {
		counted[id] = true
	}
	leases, err := tx.liveMutationLeases(ctx, now)
	if err != nil {
		return domain.RestartReadiness{}, 0, fmt.Errorf("restart readiness: %w", err)
	}
	uncounted := 0
	for _, lease := range leases {
		if !counted[lease.Holder] {
			uncounted++
		}
	}
	counts := map[domain.RestartBlockerKind]int{
		domain.RestartBlockerExecutionLaunch: launches,
		domain.RestartBlockerReviewLaunch:    len(reviews),
		domain.RestartBlockerCredentialLease: uncounted,
	}
	for kind, count := range running {
		counts[kind] += count
	}
	readiness, err := domain.NewRestartReadiness(drain, counts, now)
	if err != nil {
		return domain.RestartReadiness{}, 0, fmt.Errorf("restart readiness: %w", err)
	}
	return readiness, kept, nil
}

func (tx *ReadTx) runningCordonedLaunch(ctx context.Context, id domain.InvocationID) (bool, error) {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err != nil {
		return false, err
	}
	if domain.RunnerBackendClass(admission.Backend) != domain.BackendCordonedHostProcess {
		return false, nil
	}
	terminal, err := tx.executionTerminal(ctx, id)
	return !terminal, err
}

func (tx *ReadTx) ReviewLaunchesHeld(ctx context.Context) (int, error) {
	held, err := tx.reviewSlotsHeld(ctx)
	return len(held), err
}

func (tx *ReadTx) reviewSlotsHeld(ctx context.Context) ([]domain.InvocationID, error) {
	ids, err := queryIDs[domain.InvocationID](ctx, tx, `SELECT invocation_id FROM review_admissions`)
	if err != nil {
		return nil, fmt.Errorf("list review admissions: %w", err)
	}
	var held []domain.InvocationID
	for _, id := range ids {
		ok, err := tx.reviewSlotHeld(ctx, id)
		if err != nil {
			return nil, err
		}
		if ok {
			held = append(held, id)
		}
	}
	return held, nil
}

func (tx *ReadTx) liveMutationLeases(ctx context.Context, now time.Time) ([]domain.AuthStoreMutationLease, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return nil, err
	}
	var live []domain.AuthStoreMutationLease
	for _, identity := range identities {
		if !identity.AuthStoreMutationLease {
			continue
		}
		lease, err := tx.GetAuthStoreMutationLease(ctx, identity.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if lease.HeldAt(now) {
			live = append(live, lease)
		}
	}
	return live, nil
}
