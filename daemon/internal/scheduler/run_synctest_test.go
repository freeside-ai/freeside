package scheduler_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestRunTickerCadence pins Scheduler.Run's real time.NewTicker cadence: one
// immediate pass, then exactly one pass per interval, and a clean nil return
// on ctx cancel. Run is the scheduler's only real-stdlib-time behavior (the
// occurrence-due logic is an injected clock, already deterministic), so it is
// the daemon's first testing/synctest home per the timer-dependent-tests
// convention (AGENTS.md, daemon/README.md). The bubble's fake clock advances
// only when every goroutine is durably blocked, so the ticker fires
// deterministically with no real sleep and no wall-clock flakiness.
func TestRunTickerCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := openStore(t)

		// clock() is called exactly once per pass while no schedule is armed:
		// its only other caller fires when a schedule is consumed, which never
		// happens here. So it counts passes without touching schedule state.
		var passes atomic.Int64
		countingClock := func() time.Time {
			passes.Add(1)
			return time.Now().UTC()
		}
		s, err := scheduler.New(st, domain.ModeAttendedDev, countingClock,
			map[domain.ScheduleKind]scheduler.Registration{
				domain.SchedulePRChecksDeadline: {Handle: func(
					context.Context, domain.ScheduleEvent, domain.Schedule,
				) (scheduler.Consumption, error) {
					t.Error("no schedule armed; handler must not fire")
					return scheduler.Consumption{}, nil
				}},
			})
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx, time.Second) }()

		// Immediate pass at bubble start, then one pass per tick. Let five
		// ticks elapse in fake time, then wait for Run to settle back into its
		// select before reading the count.
		synctest.Sleep(5*time.Second + 500*time.Millisecond)
		if got := passes.Load(); got != 6 {
			t.Fatalf("passes after immediate + 5 ticks = %d, want 6", got)
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run returned %v, want nil on cancel", err)
		}
	})
}

func armDueJanitor(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return scheduler.Converge(ctx, tx, janitorSchedule(30), time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunWaitsForInFlightHandlersOnShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := openStore(t)
		armDueJanitor(t, st)
		release := make(chan struct{})
		var handlerDone atomic.Bool
		s, err := scheduler.New(st, domain.ModeAttendedDev, func() time.Time { return time.Now().UTC() },
			map[domain.ScheduleKind]scheduler.Registration{
				domain.ScheduleJanitor: {Handle: func(
					context.Context, domain.ScheduleEvent, domain.Schedule,
				) (scheduler.Consumption, error) {
					<-release
					handlerDone.Store(true)
					return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
				}},
			})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx, time.Second) }()

		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("Run returned %v while a handler was in flight", err)
		default:
		}

		close(release)
		if err := <-done; err != nil {
			t.Fatalf("Run returned %v, want nil on cancel", err)
		}
		if !handlerDone.Load() {
			t.Fatal("Run returned before its in-flight handler finished")
		}
	})
}

func TestRunStopsOnHandlerError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := openStore(t)
		armDueJanitor(t, st)
		handlerErr := errors.New("persistent health failure")
		s, err := scheduler.New(st, domain.ModeAttendedDev, func() time.Time { return time.Now().UTC() },
			map[domain.ScheduleKind]scheduler.Registration{
				domain.ScheduleJanitor: {Handle: func(
					context.Context, domain.ScheduleEvent, domain.Schedule,
				) (scheduler.Consumption, error) {
					return scheduler.Consumption{}, handlerErr
				}},
			})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx, time.Second) }()

		synctest.Sleep(500 * time.Millisecond)
		select {
		case err := <-done:
			if !errors.Is(err, handlerErr) {
				t.Fatalf("Run returned %v, want the handler error", err)
			}
		default:
			t.Fatal("Run kept looping after a handler error")
		}
	})
}
