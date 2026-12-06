package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrSimulatorInUse = fmt.Errorf("another simulator run holds the execution host: %w", ErrUncordonedUnplaced)

func (tx *ReadTx) SimulatorLaunches(
	ctx context.Context, host domain.ExecutionHostID,
) ([]domain.InvocationID, error) {
	held, err := tx.ExecutionHostLaunches(ctx, host)
	if err != nil {
		return nil, err
	}
	var launches []domain.InvocationID
	for _, admission := range held {
		if domain.RunnerBackendClass(admission.Backend).NeedsSimulator() {
			launches = append(launches, admission.InvocationID)
		}
	}
	checks, err := tx.openCordonedChecks(ctx)
	if err != nil {
		return nil, err
	}
	for _, check := range checks {
		if check.ExecutionHostID == host && check.IsolationClass.NeedsSimulator() {
			launches = append(launches, check.InvocationID)
		}
	}
	return launches, nil
}

func (tx *ReadTx) simulatorHolder(
	ctx context.Context, host domain.ExecutionHostID, invocation domain.InvocationID,
) (domain.InvocationID, error) {
	launches, err := tx.SimulatorLaunches(ctx, host)
	if err != nil {
		return "", fmt.Errorf("host %q simulator runs: %w", host, err)
	}
	for _, id := range launches {
		if id != invocation {
			return id, nil
		}
	}
	return "", nil
}

func (tx *WriteTx) RequireSimulatorFree(
	ctx context.Context, class domain.RunnerBackendClass, host domain.ExecutionHostID, invocation domain.InvocationID,
) error {
	if !class.NeedsSimulator() {
		return nil
	}
	holder, err := tx.simulatorHolder(ctx, host, invocation)
	if err != nil {
		return fmt.Errorf("simulator launch %q: %w", invocation, err)
	}
	if holder == "" {
		return nil
	}
	return fmt.Errorf("simulator launch %q on host %q, which %q holds: %w",
		invocation, host, holder,
		errors.Join(ErrSimulatorInUse, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
			Hosts: []domain.CordonedLaunchHost{{
				HostID:        host,
				Conditions:    []domain.ExecutionHostCondition{domain.ExecutionHostCordonedCountFull},
				CordonedCount: simulatorInUse(),
			}},
		}}))
}

func simulatorInUse() *domain.CordonedLaunchCount {
	return &domain.CordonedLaunchCount{Running: 1, Limit: 1}
}
