package engine

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestReconcileLoopLogsTheErrorThatStopsIt(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	failed := errors.New("store refused the pass")
	err := runReconcileLoop(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), "test loop",
		LoopCadence{Busy: time.Hour, Idle: time.Hour}, nil,
		func(context.Context) (bool, error) { return false, failed })
	if !errors.Is(err, failed) {
		t.Fatalf("loop = %v, want %v", err, failed)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), failed.Error()) {
		t.Fatalf("the stopping error was not logged:\n%s", logs.String())
	}
}

func TestReconcileLoopTreatsCancellationDuringAPassAsShutdown(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	ctx, cancel := context.WithCancel(t.Context())
	err := runReconcileLoop(ctx, slog.New(slog.NewTextHandler(&logs, nil)), "test loop",
		LoopCadence{Busy: time.Hour, Idle: time.Hour}, nil,
		func(context.Context) (bool, error) {
			cancel()
			return false, context.Canceled
		})
	if err != nil {
		t.Fatalf("loop canceled during a pass = %v, want nil", err)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("shutdown logged as a failure:\n%s", logs.String())
	}
}

func TestReconcileLoopIdleCadence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		cadence := LoopCadence{Busy: 100 * time.Millisecond, Idle: time.Second}
		go func() {
			done <- runReconcileLoop(ctx, slog.New(slog.DiscardHandler), "idle test", cadence, nil,
				func(context.Context) (bool, error) {
					passes.Add(1)
					return false, nil
				})
		}()

		synctest.Sleep(5*time.Second + 500*time.Millisecond)
		if got := passes.Load(); got != 6 {
			t.Fatalf("passes after immediate + 5 idle ticks = %d, want 6", got)
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("loop returned %v, want nil on cancel", err)
		}
	})
}

func TestReconcileLoopBusyCadence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		cadence := LoopCadence{Busy: 100 * time.Millisecond, Idle: time.Second}
		go func() {
			done <- runReconcileLoop(ctx, slog.New(slog.DiscardHandler), "busy test", cadence, nil,
				func(context.Context) (bool, error) {
					passes.Add(1)
					return true, nil
				})
		}()

		synctest.Sleep(550 * time.Millisecond)
		if got := passes.Load(); got != 6 {
			t.Fatalf("passes after immediate + 5 busy ticks = %d, want 6", got)
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("loop returned %v, want nil on cancel", err)
		}
	})
}

func TestReconcileLoopWakesEarlyWithBusySpacing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var (
			revision wakeSignal
			wake     wakeSignal
			passes   atomic.Int64
		)
		pass4Entered := make(chan struct{})
		pass4Release := make(chan struct{})
		signals := func() (<-chan struct{}, <-chan struct{}) {
			return revision.changed(), wake.changed()
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		cadence := LoopCadence{Busy: 100 * time.Millisecond, Idle: time.Second}
		go func() {
			done <- runReconcileLoop(ctx, slog.New(slog.DiscardHandler), "wake test", cadence, signals,
				func(context.Context) (bool, error) {
					if passes.Add(1) == 4 {
						close(pass4Entered)
						<-pass4Release
					}
					return false, nil
				})
		}()

		synctest.Wait()
		if got := passes.Load(); got != 1 {
			t.Fatalf("initial passes = %d, want 1", got)
		}

		synctest.Sleep(30 * time.Millisecond)
		revision.notify()
		synctest.Wait()
		if got := passes.Load(); got != 1 {
			t.Fatalf("passes 30ms after start on early revision = %d, want 1", got)
		}
		synctest.Sleep(69 * time.Millisecond)
		if got := passes.Load(); got != 1 {
			t.Fatalf("passes 99ms after start on early revision = %d, want 1", got)
		}
		synctest.Sleep(time.Millisecond)
		if got := passes.Load(); got != 2 {
			t.Fatalf("passes 100ms after start on early revision = %d, want 2", got)
		}

		synctest.Sleep(300 * time.Millisecond)
		if got := passes.Load(); got != 2 {
			t.Fatalf("passes during idle wait before wake = %d, want 2", got)
		}
		wake.notify()
		synctest.Wait()
		if got := passes.Load(); got != 3 {
			t.Fatalf("passes immediately after wake past busy spacing = %d, want 3", got)
		}

		synctest.Sleep(200 * time.Millisecond)
		revision.notify()
		<-pass4Entered
		synctest.Sleep(20 * time.Millisecond)
		revision.notify()
		close(pass4Release)
		synctest.Wait()
		if got := passes.Load(); got != 4 {
			t.Fatalf("passes right after pass 4 ended = %d, want 4", got)
		}
		synctest.Sleep(79 * time.Millisecond)
		if got := passes.Load(); got != 4 {
			t.Fatalf("passes 99ms after pass 4 started = %d, want 4", got)
		}
		synctest.Sleep(time.Millisecond)
		if got := passes.Load(); got != 5 {
			t.Fatalf("passes 100ms after pass 4 started with in-pass signal = %d, want 5", got)
		}

		synctest.Sleep(500 * time.Millisecond)
		if got := passes.Load(); got != 5 {
			t.Fatalf("passes after returning to idle = %d, want 5", got)
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("loop returned %v, want nil on cancel", err)
		}
	})
}
