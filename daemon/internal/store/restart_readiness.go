package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type RestartBlockerDetail struct {
	Kind domain.RestartBlockerKind `json:"kind"`
	ID   string                    `json:"id"`
}

func InvocationBlocker(kind domain.RestartBlockerKind, id domain.InvocationID) RestartBlockerDetail {
	return RestartBlockerDetail{Kind: kind, ID: "invocation:" + string(id)}
}

type RestartReadinessReport struct {
	Readiness            domain.RestartReadiness
	Details              []RestartBlockerDetail
	CordonedLaunchesKept int
	CordonedReviewsKept  int
}

func (tx *ReadTx) RestartReadiness(
	ctx context.Context, now time.Time, running []RestartBlockerDetail,
) (domain.RestartReadiness, error) {
	report, err := tx.RestartReadinessReport(ctx, now, running, domain.KeepCordonedNone, false)
	return report.Readiness, err
}

func (tx *ReadTx) UpdateRestartReadiness(
	ctx context.Context, now time.Time, running []RestartBlockerDetail,
) (domain.RestartReadiness, int, error) {
	report, err := tx.RestartReadinessReport(ctx, now, running, domain.KeepCordonedAllHosts, false)
	return report.Readiness, report.CordonedLaunchesKept, err
}

func (tx *ReadTx) RestartReadinessReport(
	ctx context.Context, now time.Time, running []RestartBlockerDetail, keep domain.KeepCordonedLaunches, keepReviews bool,
) (RestartReadinessReport, error) {
	if !keep.Valid() {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: invalid keep cordoned launches %q", keep)
	}
	drain, err := tx.UpdateDrainInForce(ctx)
	if err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	executions, err := tx.executionSlotsHeld(ctx, "")
	if err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	reviews, err := tx.reviewSlotsHeld(ctx)
	if err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	details := append([]RestartBlockerDetail{}, running...)
	counted := make(map[domain.InvocationID]bool, len(executions)+len(reviews))
	kept := 0
	for _, id := range executions {
		counted[id] = true
		if keep != domain.KeepCordonedNone {
			keepLaunch, err := tx.runningCordonedLaunch(ctx, id, keep)
			if err != nil {
				return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
			}
			if keepLaunch {
				kept++
				continue
			}
		}
		details = append(details, InvocationBlocker(domain.RestartBlockerExecutionLaunch, id))
	}
	keptReviews := 0
	for _, id := range reviews {
		counted[id] = true
		if keepReviews {
			keepReview, err := tx.runningCordonedReview(ctx, id)
			if err != nil {
				return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
			}
			if keepReview {
				keptReviews++
				continue
			}
		}
		details = append(details, InvocationBlocker(domain.RestartBlockerReviewLaunch, id))
	}
	leases, err := tx.liveMutationLeases(ctx, now)
	if err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	for _, lease := range leases {
		if !counted[lease.Holder] {
			details = append(details, InvocationBlocker(domain.RestartBlockerCredentialLease, lease.Holder))
		}
	}
	signIns, err := tx.liveCLIHeldHomeLeases(ctx, now)
	if err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	for _, lease := range signIns {
		details = append(details, InvocationBlocker(domain.RestartBlockerCredentialLease, lease.Holder))
	}
	slices.SortFunc(details, func(a, b RestartBlockerDetail) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	counts := make(map[domain.RestartBlockerKind]int, len(domain.AllRestartBlockerKinds))
	for _, detail := range details {
		counts[detail.Kind]++
	}
	readiness, err := domain.NewRestartReadiness(drain, counts, now)
	if err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	return RestartReadinessReport{
		Readiness:            readiness,
		Details:              details,
		CordonedLaunchesKept: kept,
		CordonedReviewsKept:  keptReviews,
	}, nil
}

func (tx *ReadTx) runningCordonedReview(ctx context.Context, id domain.InvocationID) (bool, error) {
	admission, err := tx.GetReviewAdmission(ctx, id)
	if errors.Is(err, ErrNotFound) {
		active, lookupErr := tx.ActiveJudgmentReview(ctx)
		if lookupErr != nil {
			return false, lookupErr
		}
		if active.ID == id {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	if !admission.Cordoned() || admission.Host() != domain.DaemonHostID {
		return false, nil
	}
	ended, launched, err := tx.reviewLaunchState(ctx, id)
	if err != nil {
		return false, err
	}
	return launched && !ended, nil
}

func (tx *ReadTx) runningCordonedLaunch(
	ctx context.Context, id domain.InvocationID, keep domain.KeepCordonedLaunches,
) (bool, error) {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err != nil {
		return false, err
	}
	if domain.RunnerBackendClass(admission.Backend) != domain.BackendCordonedHostProcess {
		return false, nil
	}
	switch keep {
	case domain.KeepCordonedNone:
		return false, nil
	case domain.KeepCordonedDaemonHost:
		if admission.Host() != domain.DaemonHostID {
			return false, nil
		}
	case domain.KeepCordonedAllHosts:
	}
	if !keep.Valid() {
		return false, nil
	}
	terminal, err := tx.executionTerminal(ctx, id)
	return !terminal, err
}

func (tx *ReadTx) ReviewLaunchesHeld(ctx context.Context) (int, error) {
	return tx.UnkeptReviewLaunchesHeld(ctx, false)
}

func (tx *ReadTx) UnkeptReviewLaunchesHeld(ctx context.Context, keepReviews bool) (int, error) {
	held, err := tx.reviewSlotsHeld(ctx)
	if err != nil || !keepReviews {
		return len(held), err
	}
	unkept := 0
	for _, id := range held {
		keep, err := tx.runningCordonedReview(ctx, id)
		if err != nil {
			return 0, err
		}
		if !keep {
			unkept++
		}
	}
	return unkept, nil
}

func (tx *ReadTx) reviewSlotsHeld(ctx context.Context) ([]domain.InvocationID, error) {
	ids, err := queryIDs[domain.InvocationID](ctx, tx, `SELECT invocation_id FROM review_admissions`)
	if err != nil {
		return nil, fmt.Errorf("list review admissions: %w", err)
	}
	var held []domain.InvocationID
	active, err := tx.ActiveJudgmentReview(ctx)
	if err != nil {
		return nil, err
	}
	if active.ID != "" {
		held = append(held, active.ID)
	}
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
