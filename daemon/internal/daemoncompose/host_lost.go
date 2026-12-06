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

func (g *cordonGate) refuseLost(ctx context.Context) error {
	lost, err := g.lost(ctx)
	if err != nil {
		return fmt.Errorf("%w: read whether host %q is lost: %w", stage.ErrCordonDetached, g.host, err)
	}
	if lost {
		return fmt.Errorf("%w: %s", stage.ErrCordonHostLost, g.host)
	}
	return nil
}

var errHostLostMidWait = fmt.Errorf("%w: the host was declared lost", stage.ErrCordonDetached)

const hostLostInterval = 5 * time.Second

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

type hostLeftovers interface {
	Leftovers(context.Context) (cordon.Leftovers, error)
	RequestCancellation(context.Context, string) error
	Starting() bool
}

const hostSettleTime = 3 * time.Minute

const hostLeftoversTimeout = 5 * time.Minute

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
	if empty.Before(since) {
		empty = asked
	}
	if asked.Sub(empty) < hostSettleTime {
		o.leftEmpty = empty
		return nil
	}
	cleared := false
	if err := o.store.Write(ctx, func(tx *store.WriteTx) error {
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

func (o *hostObserver) sayLeft(msg string, args ...any) {
	if said := fmt.Sprint(append([]any{msg}, args...)...); said != o.leftSaid {
		o.leftSaid = said
		o.logger.Warn(msg, append([]any{"host", string(o.host)}, args...)...)
	}
}
