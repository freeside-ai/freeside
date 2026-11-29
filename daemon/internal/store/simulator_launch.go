package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// ErrSimulatorInUse refuses a Simulator launch on a host another Simulator
// run holds. It joins the *domain.CordonedLaunchCapError the launch holds
// under, so the hold names the host as full at one, and it is an
// ErrUncordonedUnplaced: the launch waits on that host's Simulator, so it
// takes no place in the cordoned launch order.
var ErrSimulatorInUse = fmt.Errorf("another simulator run holds the execution host: %w", ErrUncordonedUnplaced)

// SimulatorLaunches returns the Simulator runs on host: every admission of a
// class that may use the Simulator there with no recorded export or outcome
// (ExecutionHostLaunches), and every check admission of such a class there
// that holds its place. A check's invocation has no execution admission, so a
// caller that loads one for a returned run tells the two apart. A run whose
// end waits on its devices is one of them, since neither is recorded until
// the wait ends. So is an admitted launch that hasn't started, whose dispatch
// reservation a refused start may have released: it starts later under the
// admission it has, with no second admitting write to refuse it.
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

// simulatorHolder is another Simulator run that holds host, or "". A run
// never holds its host against itself, so one admitted again keeps it.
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

// RequireSimulatorFree refuses a Simulator launch on a host another
// Simulator run holds (plan §5.7, The Simulator). A run's end step deletes
// its devices by comparing the host's against what stood there at its
// launch, so a second run on the host would put its own devices into that
// comparison.
//
// Tier A: placement passes over such a host already (placeAdmission); this is
// the gate, on the admission that is written, whatever chose its host. What
// it re-checks: that no other admission of a
// Simulator class on the host is without an export or an outcome, and no
// other check admission of one holds its place. It ignores
// the launch's own invocation, as a supersession needs, and does nothing for
// a class that may not use the Simulator.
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

// simulatorInUse is the count of a host whose Simulator a run holds, the
// fact a launch waiting on it shows: a host runs one Simulator run at a
// time.
func simulatorInUse() *domain.CordonedLaunchCount {
	return &domain.CordonedLaunchCount{Running: 1, Limit: 1}
}
