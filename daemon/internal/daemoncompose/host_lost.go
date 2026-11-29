package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// This file is the daemon's side of a host declared lost (#2167; plan §5.7,
// Host states): the gate's refusals.

// hostLost reads whether the operator declared a host lost. The daemon's own
// host carries no condition, and a host that isn't registered isn't lost.
func hostLost(st *store.Store) func(context.Context, domain.ExecutionHostID) (bool, error) {
	return func(ctx context.Context, id domain.ExecutionHostID) (bool, error) {
		if id == domain.DaemonHostID {
			return false, nil
		}
		var lost bool
		err := st.Read(ctx, func(tx *store.ReadTx) error {
			host, err := tx.ExecutionHost(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			lost = host.Carries(domain.ExecutionHostLost)
			return err
		})
		return lost, err
	}
}

// refuseLost refuses with ErrCordonHostLost while the gate's host is lost.
func (g *cordonGate) refuseLost(ctx context.Context) error {
	lost, err := g.lost(ctx)
	if err != nil {
		// Read as detached: nothing was sent, so recovery tries again.
		return fmt.Errorf("%w: read whether host %q is lost: %w", stage.ErrCordonDetached, g.host, err)
	}
	if lost {
		return fmt.Errorf("%w: %s", stage.ErrCordonHostLost, g.host)
	}
	return nil
}

// errHostLostMidWait ends a wait on a host declared lost while it waited. It
// reads as detached, not as ErrCordonHostLost: the host may have taken what
// was sent, so only the driver's recovery may end the attempt.
var errHostLostMidWait = fmt.Errorf("%w: the host was declared lost", stage.ErrCordonDetached)

// hostLostInterval paces the reads of whether a waited-on host was declared
// lost. A host that answers nothing would otherwise hold its waits open long
// after the operator declared it.
const hostLostInterval = 5 * time.Second

// untilHostLost runs wait until it returns or the gate's host is declared
// lost, whichever is first. It leaves a wait it gave up on to end by itself:
// with its context, its connection, or the gate's Detach.
func untilHostLost[T any](ctx context.Context, g *cordonGate, wait func() (T, error)) (T, error) {
	if g.host == domain.DaemonHostID {
		return wait()
	}
	type answer struct {
		value T
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		value, err := wait()
		answered <- answer{value, err}
	}()
	// A canceled Launch still waits for its run's end.
	ctx = context.WithoutCancel(ctx)
	ticker := time.NewTicker(hostLostInterval)
	defer ticker.Stop()
	for {
		select {
		case a := <-answered:
			return a.value, a.err
		case <-ticker.C:
			lost, err := g.lost(ctx)
			if err != nil {
				g.logger.Warn("read whether an execution host is lost", "host", string(g.host), "error", err)
			}
			if lost {
				var zero T
				return zero, errHostLostMidWait
			}
		}
	}
}
