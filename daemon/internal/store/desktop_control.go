package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrDesktopControlInUse = fmt.Errorf("another desktop-control run holds the execution host: %w", ErrUncordonedUnplaced)

func (tx *ReadTx) DesktopControlLaunches(
	ctx context.Context, host domain.ExecutionHostID,
) ([]domain.InvocationID, error) {
	held, err := tx.ExecutionHostLaunches(ctx, host)
	if err != nil {
		return nil, err
	}
	var launches []domain.InvocationID
	for _, admission := range held {
		if domain.RunnerBackendClass(admission.Backend).NeedsDesktopControl() {
			launches = append(launches, admission.InvocationID)
		}
	}
	checks, err := tx.openCordonedChecks(ctx)
	if err != nil {
		return nil, err
	}
	for _, check := range checks {
		if check.ExecutionHostID == host && check.IsolationClass.NeedsDesktopControl() {
			launches = append(launches, check.InvocationID)
		}
	}
	return launches, nil
}

func (tx *ReadTx) desktopControlHolder(
	ctx context.Context, host domain.ExecutionHostID, invocation domain.InvocationID,
) (domain.InvocationID, error) {
	launches, err := tx.DesktopControlLaunches(ctx, host)
	if err != nil {
		return "", fmt.Errorf("host %q desktop-control runs: %w", host, err)
	}
	for _, id := range launches {
		if id != invocation {
			return id, nil
		}
	}
	return "", nil
}

func (tx *WriteTx) RequireDesktopControlFree(
	ctx context.Context, class domain.RunnerBackendClass, host domain.ExecutionHostID, invocation domain.InvocationID,
) error {
	if !class.NeedsDesktopControl() {
		return nil
	}
	holder, err := tx.desktopControlHolder(ctx, host, invocation)
	if err != nil {
		return fmt.Errorf("desktop-control launch %q: %w", invocation, err)
	}
	if holder == "" {
		return nil
	}
	return fmt.Errorf("desktop-control launch %q on host %q, which %q holds: %w",
		invocation, host, holder,
		errors.Join(ErrDesktopControlInUse, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
			Hosts: []domain.CordonedLaunchHost{{
				HostID:        host,
				Conditions:    []domain.ExecutionHostCondition{domain.ExecutionHostCordonedCountFull},
				CordonedCount: desktopControlInUse(),
			}},
		}}))
}

func desktopControlInUse() *domain.CordonedLaunchCount {
	return &domain.CordonedLaunchCount{Running: 1, Limit: 1}
}
