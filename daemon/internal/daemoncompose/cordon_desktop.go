package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// hostDesktop is a host's one console. A desktop-control run captures and
// types into it, and so does the full pass of either desktop class, and of the
// cordoned class where the launcher holds an approval
// (cordon.HostFacts.PassUsesDesktop), so a pass and a run never use it
// together, and neither do two passes. A pass holds it
// throughout. A launch takes it only to say that it has begun: what keeps
// passes out after that is the launch itself while this process waits on it,
// and its run on the host.
//
// Tier A: it decides whether a pass may capture and type on a host. What it
// re-checks each time, against the store and the host's launcher rather than
// anything the daemon remembers, is whether a desktop-control run may have
// started there. A host that doesn't answer may have one, and so may one
// declared lost, whose runs' attempts ended without asking it.
type hostDesktop struct {
	// held is taken by sending to it.
	held chan struct{}
	// launching counts the launches this process waits on.
	launching atomic.Int32
	// launches lists the run ids of the desktop-control runs the host holds,
	// admitted ones that haven't started among them. A verification's checks
	// are every run its admission can have started.
	launches func(context.Context) ([]string, error)
	// started asks the host whether a run's directory exists there.
	started func(context.Context, string) (bool, error)
	// facts are the host's as last heard, or nil.
	facts func() *cordon.HostFacts
	// lost reports whether the operator declared the host lost.
	lost func(context.Context) (bool, error)
}

func newHostDesktop(st *store.Store, host domain.ExecutionHostID) *hostDesktop {
	desktop := &hostDesktop{
		held: make(chan struct{}, 1),
		launches: func(ctx context.Context) ([]string, error) {
			var runs []string
			err := st.Read(ctx, func(tx *store.ReadTx) error {
				launches, err := tx.DesktopControlLaunches(ctx, host)
				if err != nil {
					return err
				}
				for _, id := range launches {
					check, found, err := tx.CordonedCheckAdmission(ctx, id)
					if err != nil {
						return err
					}
					if found {
						runs = append(runs, engine.CordonedCheckRunIDs(id, check.Commands)...)
					} else {
						runs = append(runs, claude.RunIDFor(id))
					}
				}
				return nil
			})
			return runs, err
		},
		started: func(context.Context, string) (bool, error) {
			return false, errors.New("no launcher to ask")
		},
		facts: func() *cordon.HostFacts { return nil },
		lost:  func(ctx context.Context) (bool, error) { return hostLost(st)(ctx, host) },
	}
	if host == domain.DaemonHostID {
		// The daemon's own backend makes no pass that uses the desktop
		// (cordon.New), whatever its program holds.
		desktop.facts = func() *cordon.HostFacts { return &cordon.HostFacts{} }
	}
	return desktop
}

// mayBeUsedByPass says whether class's full pass uses the desktop of some
// host. A pass of such a class asks for every host's: the facts last heard can
// be older than an approval, and the launcher's own lock isn't enough, since a
// launcher that restarted doesn't hold it for a run it only recovered.
func mayBeUsedByPass(class domain.RunnerBackendClass) bool {
	return cordon.HostFacts{ScreenRecording: true, Accessibility: true}.PassUsesDesktop(class)
}

// usedByPass says whether class's full pass uses the desktop, as the host was
// last heard. One that hasn't been heard from may hold an approval.
func (d *hostDesktop) usedByPass(class domain.RunnerBackendClass) bool {
	if facts := d.facts(); facts != nil {
		return facts.PassUsesDesktop(class)
	}
	return mayBeUsedByPass(class)
}

// controllable says whether the host, as last heard, can grant desktop
// control.
func (d *hostDesktop) controllable() bool {
	facts := d.facts()
	return facts != nil && facts.DesktopControl()
}

func (d *hostDesktop) release() { <-d.held }

// take waits for the desktop until ctx ends. The holder releases it.
func (d *hostDesktop) take(ctx context.Context) error {
	select {
	case d.held <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// free reports, without waiting, that no pass holds the desktop.
func (d *hostDesktop) free() bool {
	select {
	case d.held <- struct{}{}:
		d.release()
		return true
	default:
		return false
	}
}

// launch waits out a pass that holds the desktop, then keeps passes off it
// until the returned function is called, when the launch has returned. A run
// the launch leaves on the host keeps them off after that (inUse).
func (d *hostDesktop) launch(ctx context.Context) (ended func(), err error) {
	if err := d.take(ctx); err != nil {
		return nil, err
	}
	defer d.release()
	// take may have won against a context that had ended too.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.launching.Add(1)
	return func() { d.launching.Add(-1) }, nil
}

// inUse reports whether a desktop-control run may have started on the host
// and not ended, for a pass that holds the desktop.
//
// An admitted launch that hasn't started isn't in the way, and must not be:
// after the launcher restarts, that launch waits for a pass to declare its
// class again, so a pass that waited for it would leave both waiting.
func (d *hostDesktop) inUse(ctx context.Context) (bool, error) {
	if d.launching.Load() > 0 {
		return true, nil
	}
	launches, err := d.launches(ctx)
	if err != nil {
		return false, fmt.Errorf("read the host's desktop-control runs: %w", err)
	}
	for _, runID := range launches {
		startedCtx, cancel := context.WithTimeout(ctx, hostHelloTimeout)
		started, err := d.started(startedCtx, runID)
		cancel()
		if started || err != nil {
			return true, nil //nolint:nilerr // a host that can't say may have the run
		}
	}
	// Read after the runs, since a declaration is what ends a run that may
	// still be alive: one missing above because of it finds the host lost
	// here. The condition clears only once the host reports nothing left.
	lost, err := d.lost(ctx)
	if err != nil {
		return false, fmt.Errorf("read whether the host is lost: %w", err)
	}
	return lost, nil
}
