package engine

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

type LoopCadence struct {
	Busy time.Duration
	Idle time.Duration
}

func (c LoopCadence) validate(name string) error {
	if c.Busy <= 0 {
		return fmt.Errorf("%s: busy interval %s must be positive", name, c.Busy)
	}
	if c.Idle <= 0 {
		return fmt.Errorf("%s: idle interval %s must be positive", name, c.Idle)
	}
	if c.Busy > c.Idle {
		return fmt.Errorf("%s: busy interval %s exceeds idle interval %s", name, c.Busy, c.Idle)
	}
	return nil
}

type wakeSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (s *wakeSignal) changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *wakeSignal) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}

func (s *wakeSignal) afterDone(wg *sync.WaitGroup, done <-chan struct{}) {
	if s == nil || done == nil {
		return
	}
	wg.Go(func() {
		<-done
		s.notify()
	})
}

func runReconcileLoop(
	ctx context.Context,
	logger *slog.Logger,
	name string,
	cadence LoopCadence,
	signals func() (revision, wake <-chan struct{}),
	pass func(context.Context) (busy bool, err error),
) error {
	if err := cadence.validate(name); err != nil {
		return err
	}
	logger = logger.With("loop", name)
	logger.Info("reconcile loop started", "busy_interval", cadence.Busy, "idle_interval", cadence.Idle)
	for {
		var revision, wake <-chan struct{}
		if signals != nil {
			revision, wake = signals()
		}
		started := time.Now()
		busy, err := pass(ctx)
		if err != nil {
			if ctx.Err() != nil {
				logger.Info("reconcile loop stopped during shutdown")
				return nil
			}
			logger.Error("reconcile pass failed", "error", err)
			return err
		}
		logger.Debug("reconcile pass complete")
		if !waitReconcileTurn(ctx, started, cadence, busy, revision, wake) {
			logger.Info("reconcile loop stopped")
			return nil
		}
	}
}

func waitReconcileTurn(
	ctx context.Context, started time.Time, cadence LoopCadence, busy bool, revision, wake <-chan struct{},
) bool {
	if ctx.Err() != nil {
		return false
	}
	if busy {
		return waitUntil(ctx, started.Add(cadence.Busy))
	}
	remaining := time.Until(started.Add(cadence.Idle))
	if remaining <= 0 {
		return true
	}
	timer := time.NewTimer(remaining)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
		return true
	case <-revision:
		timer.Stop()
	case <-wake:
		timer.Stop()
	}
	return waitUntil(ctx, started.Add(cadence.Busy))
}

func waitUntil(ctx context.Context, deadline time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return true
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
