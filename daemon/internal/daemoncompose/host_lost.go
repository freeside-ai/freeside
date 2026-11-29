package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// This file is the daemon's side of a host declared lost (#2167; plan §5.7,
// Host states): the gate's refusals, and the one way lost clears.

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

// hostLeftovers is what a host observer asks of a lost host's launcher.
type hostLeftovers interface {
	Leftovers(context.Context) (cordon.Leftovers, error)
	RequestCancellation(context.Context, string) error
	// Starting reports whether a launch sent to the host hasn't returned.
	Starting() bool
}

// hostSettleTime is how long a lost host's reports name nothing before lost
// clears. A launch whose connection dropped may sit in either machine's
// buffers, past what Starting sees, and reach the launcher after a first
// report. TCP sends such bytes again at most about a minute after the path
// returns, and each report before that shows the path is back.
const hostSettleTime = 3 * time.Minute

// hostLeftoversTimeout bounds a report. The host may list its devices and
// ask about each run's processes for it.
const hostLeftoversTimeout = 5 * time.Minute

// settleLost reads what is left on a host that carries lost, asks the host to
// cancel each run it names, and clears lost once nothing is left. It is
// called with the host reached.
//
// It is a Tier A gate. lost clears only when complete, valid reports named
// nothing for hostSettleTime, the daemon held no attempt on the host and no
// launch was on its way there before the first of them was asked for, and
// lost is the one they were asked for. A host that can't be asked, a launcher
// too old to know the question, and a report that fails validation leave it.
func (o *hostObserver) settleLost(ctx context.Context) error {
	empty := o.leftEmpty
	o.leftEmpty = time.Time{}
	var since time.Time
	var lost bool
	var held []string
	asked := o.now()
	if err := o.store.Read(ctx, func(tx *store.ReadTx) (err error) {
		if since, lost, err = lostSince(ctx, tx, o.host); err != nil || !lost {
			return err
		}
		held, err = heldLaunches(ctx, tx, o.host)
		return err
	}); err != nil || !lost {
		return err
	}
	// Read after the attempts: one that ended before that read, and so isn't
	// held, gave up its wait before this, and its launch may still be out.
	starting := o.left.Starting()
	reportCtx, cancel := context.WithTimeout(ctx, hostLeftoversTimeout)
	left, err := o.left.Leftovers(reportCtx)
	cancel()
	if ctx.Err() != nil || errors.Is(err, cordon.ErrDetached) {
		return nil
	}
	if err != nil {
		o.sayLeft("read what is left on a lost execution host", "error", err.Error())
		return nil
	}
	for _, runID := range left.Runs {
		cancelCtx, cancel := context.WithTimeout(ctx, hostHelloTimeout)
		err := o.left.RequestCancellation(cancelCtx, runID)
		cancel()
		// A launch that has not claimed its run yet has none to cancel; the
		// next report names it again.
		if err != nil && ctx.Err() == nil {
			o.logger.Warn("cancel a run left on a lost execution host", "host", string(o.host), "run", runID, "error", err)
		}
	}
	if !left.Empty() {
		o.sayLeft("a lost execution host isn't empty yet", "complete", left.Complete,
			"runs", strings.Join(left.Runs, " "), "devices", strings.Join(left.Marked, " "),
			"running_devices", strings.Join(left.Running, " "))
		return nil
	}
	if len(held) > 0 || starting {
		o.sayLeft("a lost execution host still holds attempts", "invocations", strings.Join(held, " "))
		return nil
	}
	// A second declaration starts the wait over, since its attempts may have
	// reached the host after the first report.
	if empty.Before(since) {
		empty = asked
	}
	if asked.Sub(empty) < hostSettleTime {
		o.leftEmpty = empty
		return nil
	}
	cleared := false
	if err := o.store.Write(ctx, func(tx *store.WriteTx) error {
		// Re-checked here, since the report took a while. The attempts need
		// no second look: admission refuses a lost host, so none can join
		// while this is the same lost.
		now, lost, err := lostSince(ctx, &tx.ReadTx, o.host)
		if err != nil || !lost || !now.Equal(since) {
			return err
		}
		cleared, err = tx.ClearExecutionHostCondition(ctx, o.host, domain.ExecutionHostLost)
		return err
	}); err != nil || !cleared {
		return err
	}
	o.leftSaid = ""
	o.changed()
	o.logger.Info("execution host no longer lost: nothing of the daemon's is left on it", "host", string(o.host))
	return nil
}

// lostSince is when the host was declared lost, and whether it is.
func lostSince(ctx context.Context, tx *store.ReadTx, id domain.ExecutionHostID) (time.Time, bool, error) {
	host, err := tx.ExecutionHost(ctx, id)
	if err != nil {
		return time.Time{}, false, err
	}
	for _, c := range host.Conditions {
		if c.Condition == domain.ExecutionHostLost {
			return c.Since, true, nil
		}
	}
	return time.Time{}, false, nil
}

// heldLaunches are the invocations the daemon still holds on the host.
func heldLaunches(ctx context.Context, tx *store.ReadTx, id domain.ExecutionHostID) ([]string, error) {
	admissions, err := tx.ExecutionHostLaunches(ctx, id)
	if err != nil {
		return nil, err
	}
	var held []string
	for _, a := range admissions {
		held = append(held, string(a.InvocationID))
	}
	return held, nil
}

// sayLeft logs why lost stays, once for as long as it stays the same.
func (o *hostObserver) sayLeft(msg string, args ...any) {
	if said := fmt.Sprint(append([]any{msg}, args...)...); said != o.leftSaid {
		o.leftSaid = said
		o.logger.Warn(msg, append([]any{"host", string(o.host)}, args...)...)
	}
}
