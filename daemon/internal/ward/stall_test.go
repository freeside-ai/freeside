package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type stallCalls struct {
	mu    sync.Mutex
	calls []bool
	err   error
}

func (c *stallCalls) hook(_ context.Context, report StallReport) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, report.Stalled)
	return c.err
}

func (c *stallCalls) got() []bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func TestStallWatchReportsTransitionsOnce(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	now, lastByte := start, time.Time{}
	var rec stallCalls
	cfg := testConfig().withDefaults()
	cfg.StallInterval = 5 * time.Minute
	cfg.Now = func() time.Time { return now }
	hs := testHandoffSpec()
	var silences []*WriterSilence
	hs.Stall = func(ctx context.Context, report StallReport) error {
		if report.Stalled {
			silences = append(silences, report.Silence)
		}
		return rec.hook(ctx, report)
	}
	w := newStallWatch(context.Background(), cfg, hs, func() time.Time { return lastByte })

	pollAt := func(offset time.Duration, cpu *cpuSample) {
		t.Helper()
		now = start.Add(offset)
		w.poll(nil, cpu)
		w.calls.Wait()
	}
	cpuAt := func(offset time.Duration, usedSeconds uint64) *cpuSample {
		return &cpuSample{at: start.Add(offset), usec: usedSeconds * 1_000_000}
	}
	pollAt(time.Minute, cpuAt(30*time.Second, 3))
	pollAt(5*time.Minute-time.Nanosecond, cpuAt(4*time.Minute+30*time.Second, 50))
	if got := rec.got(); len(got) != 0 {
		t.Fatalf("reports before the interval = %v", got)
	}
	pollAt(5*time.Minute, cpuAt(5*time.Minute, 63))
	pollAt(6*time.Minute, cpuAt(6*time.Minute, 64))
	lastByte = start.Add(7 * time.Minute)
	pollAt(7*time.Minute, cpuAt(6*time.Minute+30*time.Second, 65))
	pollAt(8*time.Minute, nil)
	pollAt(12*time.Minute, nil)
	w.finish()

	if got, want := rec.got(), []bool{true, false, true, false}; !slices.Equal(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
	want := WriterSilence{CPU: time.Minute, Over: 4*time.Minute + 30*time.Second}
	if len(silences) != 2 || silences[0] == nil || *silences[0] != want || silences[1] != nil {
		t.Fatalf("stalled reports' silence = %+v, want %+v from the CPU used since the last provider byte, then none without a CPU sample", silences, want)
	}
}

func TestStallWatchRetriesFailedReport(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	now := start
	rec := stallCalls{err: errors.New("store unavailable")}
	cfg := testConfig().withDefaults()
	cfg.StallInterval = time.Minute
	cfg.Now = func() time.Time { return now }
	hs := testHandoffSpec()
	hs.Stall = rec.hook
	w := newStallWatch(context.Background(), cfg, hs, func() time.Time { return time.Time{} })

	for _, offset := range []time.Duration{time.Minute, 2 * time.Minute} {
		now = start.Add(offset)
		w.poll(nil, nil)
		w.calls.Wait()
	}
	w.finish()
	if got, want := rec.got(), []bool{true, true}; !slices.Equal(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
}

func TestStallWatchSlowReportStaysOffThePollPath(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	now := start
	release := make(chan struct{})
	var rec stallCalls
	cfg := testConfig().withDefaults()
	cfg.StallInterval = time.Minute
	cfg.Now = func() time.Time { return now }
	hs := testHandoffSpec()
	hs.Stall = func(ctx context.Context, report StallReport) error {
		if report.Stalled {
			<-release
		}
		return rec.hook(ctx, report)
	}
	w := newStallWatch(context.Background(), cfg, hs, func() time.Time { return time.Time{} })

	now = start.Add(time.Minute)
	w.poll(nil, nil)
	now = start.Add(2 * time.Minute)
	w.poll(nil, nil)
	close(release)
	w.finish()
	if got, want := rec.got(), []bool{true, false}; !slices.Equal(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
}

func TestHandoffStallWatchLeavesWriterBudget(t *testing.T) {
	t.Parallel()
	names := namesFor(testHandoffSpec().RunID)
	type outcome struct {
		err      string
		inspects int
		sleeps   int
		reports  []bool
	}
	run := func(t *testing.T, hook *stallCalls) outcome {
		t.Helper()
		fx := newHandoffFixture(t)
		fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
		clock := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		sleeps := 0
		fx.cfg.StallInterval = 3 * fx.cfg.PollInterval
		fx.cfg.Now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return clock
		}
		fx.cfg.Sleep = func(_ context.Context, d time.Duration) error {
			clockMu.Lock()
			defer clockMu.Unlock()
			clock = clock.Add(d)
			sleeps++
			return nil
		}
		hs := testHandoffSpec()
		if hook != nil {
			hs.Stall = hook.hook
		}
		_, err := fx.backend(t).Handoff(context.Background(), hs)
		wantCheckFailure(t, err, CheckWriterTermination)
		fx.assertReaped(t)
		o := outcome{err: err.Error(), sleeps: sleeps}
		fx.rt.mu.Lock()
		for _, c := range fx.rt.calls {
			if c == "inspect "+names.Agent {
				o.inspects++
			}
		}
		fx.rt.mu.Unlock()
		if hook != nil {
			o.reports = hook.got()
		}
		return o
	}

	baseline := run(t, nil)
	if baseline.inspects == 0 || !strings.Contains(baseline.err, "never observed") {
		t.Fatalf("baseline = %+v, want a poll-budget writer termination", baseline)
	}
	for _, tc := range []struct {
		name string
		hook *stallCalls
		want []bool
	}{
		{"accepted", &stallCalls{}, []bool{true, false}},
		{"failing", &stallCalls{err: errors.New("store unavailable")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, tc.hook)
			if got.err != baseline.err || got.inspects != baseline.inspects || got.sleeps != baseline.sleeps {
				t.Fatalf("with watch = %+v, without = %+v", got, baseline)
			}
			if tc.want != nil && !slices.Equal(got.reports, tc.want) {
				t.Fatalf("reports = %v, want %v", got.reports, tc.want)
			}
			if tc.want == nil && (len(got.reports) == 0 || slices.Contains(got.reports, false)) {
				t.Fatalf("failing reports = %v, want retried stall reports and no conclusion", got.reports)
			}
		})
	}
}

func TestHandoffSpecStallHookLeavesJournalDigest(t *testing.T) {
	t.Parallel()
	without := testHandoffSpec()
	with := testHandoffSpec()
	with.Stall = func(context.Context, StallReport) error { return nil }
	a, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("Stall hook changed the marshalled spec")
	}
	da, err := specDigest(without)
	if err != nil {
		t.Fatal(err)
	}
	db, err := specDigest(with)
	if err != nil {
		t.Fatal(err)
	}
	if da != db {
		t.Fatalf("spec digest %s with hook, %s without", db, da)
	}
}

type stallTestListener struct {
	closed chan struct{}
	once   sync.Once
}

func (l *stallTestListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *stallTestListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*stallTestListener) Addr() net.Addr { return &net.TCPAddr{Port: 12345} }

func newStallHandoffFixture(t *testing.T) *handoffFixture {
	t.Helper()
	fx := newHandoffFixture(t)
	fx.cfg.listenEgressProxy = func() (net.Listener, error) {
		return &stallTestListener{closed: make(chan struct{})}, nil
	}
	fx.cfg.Sleep = sleepContext
	fx.cfg.Now = time.Now
	fx.cfg.PollInterval = time.Second
	fx.cfg.WriterStopTimeout = 3 * time.Second
	fx.cfg.ExporterTimeout = 3 * time.Second
	fx.cfg.StallInterval = time.Second
	return fx
}

func TestHandoffStallDeadlineDoesNotDelayWriterStop(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		name := "budget"
		if cancelled {
			name = "cancellation"
		}
		t.Run(name, func(t *testing.T) {
			type outcome struct {
				stop, returned, hookReturned time.Duration
				err                          string
				calls                        []bool
			}
			run := func(withHook bool) (got outcome) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					fx := newStallHandoffFixture(t)
					hs := testHandoffSpec()
					names := namesFor(hs.RunID)
					fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
					fx.rt.onStop = func(id string) error {
						if id == names.Agent {
							got.stop = time.Since(start)
						}
						return nil
					}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					if cancelled {
						go func() {
							time.Sleep(4500 * time.Millisecond)
							cancel()
						}()
					}
					if withHook {
						hs.Stall = func(ctx context.Context, report StallReport) error {
							stalled := report.Stalled
							got.calls = append(got.calls, stalled)
							<-ctx.Done()
							got.hookReturned = time.Since(start)
							return ctx.Err()
						}
					}
					_, err := fx.backend(t).Handoff(ctx, hs)
					wantCheckFailure(t, err, CheckWriterTermination)
					if cancelled && !strings.Contains(err.Error(), context.Canceled.Error()) {
						t.Fatalf("error = %v, want caller cancellation", err)
					}
					got.err = err.Error()
					got.returned = time.Since(start)
					fx.assertReaped(t)
				})
				return got
			}
			baseline, got := run(false), run(true)
			if baseline.stop == 0 || got.stop != baseline.stop {
				t.Fatalf("writer stop with hook = %s, without = %s", got.stop, baseline.stop)
			}
			if got.err != baseline.err {
				t.Fatalf("error with hook = %q, without = %q", got.err, baseline.err)
			}
			if !slices.Equal(got.calls, []bool{true}) {
				t.Fatalf("calls = %v, want one failed raise and no clear", got.calls)
			}
			if got.hookReturned <= got.stop || got.returned < got.hookReturned {
				t.Fatalf("notice was not joined after stop: %+v", got)
			}
		})
	}
}

func TestHandoffStallClearFollowsRaiseAfterWriterStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fx := newStallHandoffFixture(t)
		hs := testHandoffSpec()
		names := namesFor(hs.RunID)
		fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
		var stopped, raised, clearStarted, cleared time.Time
		var calls []bool
		fx.rt.onStop = func(id string) error {
			if id == names.Agent {
				stopped = time.Now()
			}
			return nil
		}
		hs.Stall = func(_ context.Context, report StallReport) error {
			stalled := report.Stalled
			calls = append(calls, stalled)
			if stalled {
				time.Sleep(30 * time.Second)
				raised = time.Now()
			} else {
				clearStarted = time.Now()
				time.Sleep(30 * time.Second)
				cleared = time.Now()
			}
			return nil
		}
		_, err := fx.backend(t).Handoff(context.Background(), hs)
		wantCheckFailure(t, err, CheckWriterTermination)
		if !slices.Equal(calls, []bool{true, false}) {
			t.Fatalf("calls = %v, want raise then clear", calls)
		}
		if stopped.IsZero() || !stopped.Before(raised) || clearStarted.Before(raised) || !stopped.Before(clearStarted) {
			t.Fatalf("stop %s, raise returned %s, clear started %s", stopped, raised, clearStarted)
		}
		if cleared.IsZero() || time.Now().Before(cleared) {
			t.Fatal("handoff returned before the clear finished")
		}
		fx.assertReaped(t)
	})
}

func TestHandoffStallRecoveryStillSucceeds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fx := newStallHandoffFixture(t)
		fx.cfg.WriterStopTimeout = 10 * time.Second
		hs := testHandoffSpec()
		fx.rt.runningInspects[namesFor(hs.RunID).Agent] = 3
		var calls stallCalls
		hs.Stall = calls.hook
		fx.rt.onDeleteContainer = func(id string) (bool, error) {
			if id == namesFor(hs.RunID).Agent {
				if got := calls.got(); !slices.Equal(got, []bool{true, false}) {
					t.Errorf("calls at writer deletion = %v, want completed raise and clear", got)
				}
			}
			return false, nil
		}
		result, err := fx.backend(t).Handoff(context.Background(), hs)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
		if got := calls.got(); !slices.Equal(got, []bool{true, false}) {
			t.Fatalf("calls = %v, want raise then clear", got)
		}
		fx.assertReaped(t)
	})
}
