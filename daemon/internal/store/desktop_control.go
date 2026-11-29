package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// ErrDesktopControlInUse refuses a desktop-control launch on a host another
// desktop-control run holds. It joins the *domain.CordonedLaunchCapError the
// launch holds under, so the hold names the host as full at one, and it is an
// ErrUncordonedUnplaced: the launch waits on that host's desktop, so it takes
// no place in the cordoned launch order.
var ErrDesktopControlInUse = fmt.Errorf("another desktop-control run holds the execution host: %w", ErrUncordonedUnplaced)

// DesktopControlLaunches returns the desktop-control runs on host: every
// admission of a class that may control the desktop there with no recorded
// export or outcome (ExecutionHostLaunches), and every check admission of one
// that holds its place. An admitted launch that hasn't started is one of
// them, for the reason SimulatorLaunches gives.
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

// desktopControlHolder is another desktop-control run that holds host, or "".
// A run never holds its host against itself, so one admitted again keeps it.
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

// RequireDesktopControlFree refuses a desktop-control launch on a host
// another desktop-control run holds (plan §5.7, Desktop control). Both runs
// would share one console, and the approvals reach every run on the host, so
// one run could capture and type into the other's windows.
//
// Tier A: placement passes over such a host already (placeAdmission); this is
// the gate, on the admission that is written, whatever chose its host. What
// it re-checks: that no other admission of a desktop-control class on the
// host is without an export or an outcome, and no other check admission of one
// holds its place. It ignores the launch's own
// invocation, as a supersession needs, and does nothing for a class that may
// not control the desktop.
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

// desktopControlInUse is the count of a host whose desktop a run holds, the
// fact a launch waiting on it shows: a host runs one desktop-control run at a
// time.
func desktopControlInUse() *domain.CordonedLaunchCount {
	return &domain.CordonedLaunchCount{Running: 1, Limit: 1}
}
