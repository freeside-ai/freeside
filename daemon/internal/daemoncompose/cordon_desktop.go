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

type hostDesktop struct {
	held      chan struct{}
	launching atomic.Int32
	launches  func(context.Context) ([]string, error)
	started   func(context.Context, string) (bool, error)
	facts     func() *cordon.HostFacts
	lost      func(context.Context) (bool, error)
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
		desktop.facts = func() *cordon.HostFacts { return &cordon.HostFacts{} }
	}
	return desktop
}

func mayBeUsedByPass(class domain.RunnerBackendClass) bool {
	return cordon.HostFacts{ScreenRecording: true, Accessibility: true}.PassUsesDesktop(class)
}

func (d *hostDesktop) usedByPass(class domain.RunnerBackendClass) bool {
	if facts := d.facts(); facts != nil {
		return facts.PassUsesDesktop(class)
	}
	return mayBeUsedByPass(class)
}

func (d *hostDesktop) controllable() bool {
	facts := d.facts()
	return facts != nil && facts.DesktopControl()
}

func (d *hostDesktop) release() { <-d.held }

func (d *hostDesktop) take(ctx context.Context) error {
	select {
	case d.held <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *hostDesktop) free() bool {
	select {
	case d.held <- struct{}{}:
		d.release()
		return true
	default:
		return false
	}
}

func (d *hostDesktop) launch(ctx context.Context) (ended func(), err error) {
	if err := d.take(ctx); err != nil {
		return nil, err
	}
	defer d.release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.launching.Add(1)
	return func() { d.launching.Add(-1) }, nil
}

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
			return true, nil
		}
	}
	lost, err := d.lost(ctx)
	if err != nil {
		return false, fmt.Errorf("read whether the host is lost: %w", err)
	}
	return lost, nil
}
