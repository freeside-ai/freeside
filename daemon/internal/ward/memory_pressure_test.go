package ward

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testDeclaredBytes = uint64(2048) << 20

func thrashingSample(reads uint64) ContainerStats {
	return ContainerStats{
		MemoryUsageBytes: testDeclaredBytes - testDeclaredBytes/50, MemoryUsageObserved: true,
		MemoryLimitBytes: testDeclaredBytes, MemoryLimitObserved: true,
		BlockReadBytes: reads, BlockReadObserved: true,
		CPUUsageUsec: reads / thrashStep * uint64(time.Second/time.Microsecond), CPUUsageObserved: true,
	}
}

var thrashStep = memoryPressureRereadMultiple * testDeclaredBytes / uint64(time.Minute/memoryPressureSampleInterval)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return nil
}

func thrashingWriterFixture(t *testing.T) (*handoffFixture, HandoffSpec, *fakeClock) {
	t.Helper()
	fx := newHandoffFixture(t)
	clock := &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	fx.cfg.Now, fx.cfg.Sleep = clock.Now, clock.Sleep
	fx.cfg.PollInterval = memoryPressureSampleInterval
	fx.cfg.WriterStopTimeout = time.Hour
	hs := markerWriterSpec(fx, "137")
	fx.rt.writerStatus = 137
	names := namesFor(hs.RunID)
	fx.rt.runningInspects[names.Agent] = math.MaxInt - 1
	var reads uint64
	fx.rt.onStats = func(id string) (ContainerStats, error) {
		reads += thrashStep
		s := thrashingSample(reads)
		s.ID = id
		return s, nil
	}
	return fx, hs, clock
}

func TestHandoffEndsAWriterThrashingAtItsMemoryLimit(t *testing.T) {
	t.Parallel()
	fx, hs, clock := thrashingWriterFixture(t)
	j := fx.journalled()
	var logs bytes.Buffer
	fx.cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	names := namesFor(hs.RunID)
	start := clock.Now()
	fx.cfg.StallInterval = 2 * time.Minute
	var reportsMu sync.Mutex
	var reports []StallReport
	hs.Stall = func(_ context.Context, r StallReport) error {
		reportsMu.Lock()
		defer reportsMu.Unlock()
		reports = append(reports, r)
		return nil
	}
	var ended time.Time
	var endArgv []string
	fx.rt.onExecRead = func(_ context.Context, id string, argv []string, _ int) ([]byte, error) {
		if id != names.Agent {
			return nil, errors.New("exec into an unexpected container")
		}
		ended, endArgv = clock.Now(), argv
		fx.rt.mu.Lock()
		fx.rt.runningInspects[names.Agent] = 0
		fx.rt.mu.Unlock()
		return nil, nil
	}

	_, err := fx.runSpec(t, hs)
	var limit *MemoryLimitError
	if !errors.As(err, &limit) || !errors.Is(err, ErrWriterFailed) {
		t.Fatalf("Handoff error = %v, want a MemoryLimitError over ErrWriterFailed", err)
	}
	if limit.Class != LaunchWriter || limit.Size != hs.Size {
		t.Fatalf("named %s at %s, want writer at %s", limit.Class, limit.Size, hs.Size)
	}
	if !slices.Equal(endArgv, writerEndCommand()) {
		t.Fatalf("end command = %q, want %q", endArgv, writerEndCommand())
	}
	if held := ended.Sub(start); held < MemoryPressureEndWindow {
		t.Fatalf("writer ended %s after start, want at least the %s end window", held, MemoryPressureEndWindow)
	}
	if rec := j.snapshot(hs.RunID); rec == nil || !rec.WriterMemoryLimitKill {
		t.Fatalf("journal record = %+v, want the memory-limit kill marked", rec)
	}
	reportsMu.Lock()
	if len(reports) == 0 || reports[0].MemoryPressure != nil || reports[0].Silence == nil ||
		reports[0].Silence.CPU <= 0 || reports[0].Silence.Over <= 0 {
		t.Errorf("first stall report = %+v, want a silence report carrying the writer's CPU use", reports)
	}
	reportsMu.Unlock()
	for _, want := range []string{
		`msg="ward launch"`, "ended=memory_limit", "memory_limit_kill=true",
		"thrash_read_bytes_per_minute=" + strconv.FormatUint(2*thrashStep, 10),
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, logs.String())
		}
	}
	fx.assertReaped(t)
}

func TestHandoffThrashWatchLeavesTheWriterStopLimit(t *testing.T) {
	t.Parallel()
	type outcome struct {
		err      string
		inspects int
		elapsed  time.Duration
	}
	run := func(t *testing.T, thrashing bool) outcome {
		t.Helper()
		fx, hs, clock := thrashingWriterFixture(t)
		fx.cfg.WriterStopTimeout = MemoryPressureEndWindow - time.Minute
		if !thrashing {
			fx.rt.onStats = func(string) (ContainerStats, error) { return ContainerStats{}, errors.New("stats unavailable") }
		}
		fx.rt.onExecRead = func(context.Context, string, []string, int) ([]byte, error) {
			t.Error("writer ended before its stop limit could end it")
			return nil, nil
		}
		start := clock.Now()
		_, err := fx.runSpec(t, hs)
		wantCheckFailure(t, err, CheckWriterTermination)
		fx.assertReaped(t)
		o := outcome{err: err.Error(), elapsed: clock.Now().Sub(start)}
		fx.rt.mu.Lock()
		defer fx.rt.mu.Unlock()
		for _, c := range fx.rt.calls {
			if c == "inspect "+namesFor(hs.RunID).Agent {
				o.inspects++
			}
		}
		return o
	}
	without, with := run(t, false), run(t, true)
	if with != without {
		t.Fatalf("with thrash = %+v, with failing stats = %+v", with, without)
	}
}

type scriptedStatsRuntime struct {
	stubRuntime
	samples []func() (ContainerStats, error)
	next    int
	reads   uint64
	ends    int
	endErr  error
}

func (r *scriptedStatsRuntime) Stats(context.Context, string) (ContainerStats, error) {
	sample := r.samples[min(r.next, len(r.samples)-1)]
	r.next++
	return sample()
}

func (r *scriptedStatsRuntime) ExecRead(context.Context, string, []string, int) ([]byte, error) {
	r.ends++
	return nil, r.endErr
}

func TestThrashWatchEndsOnlySustainedRereadsAtTheLimit(t *testing.T) {
	t.Parallel()
	thrash := func(r *scriptedStatsRuntime) func() (ContainerStats, error) {
		return func() (ContainerStats, error) {
			r.reads += thrashStep
			return thrashingSample(r.reads), nil
		}
	}
	type step func(r *scriptedStatsRuntime) func() (ContainerStats, error)
	below := func(r *scriptedStatsRuntime) func() (ContainerStats, error) {
		return func() (ContainerStats, error) {
			r.reads += thrashStep - 1
			return thrashingSample(r.reads), nil
		}
	}
	underLimit := func(r *scriptedStatsRuntime) func() (ContainerStats, error) {
		return func() (ContainerStats, error) {
			r.reads += thrashStep
			s := thrashingSample(r.reads)
			s.MemoryUsageBytes = testDeclaredBytes / 2
			return s, nil
		}
	}
	failed := func(*scriptedStatsRuntime) func() (ContainerStats, error) {
		return func() (ContainerStats, error) { return ContainerStats{}, errors.New("stats exited") }
	}
	otherLimit := func(r *scriptedStatsRuntime) func() (ContainerStats, error) {
		return func() (ContainerStats, error) {
			r.reads += 4 * thrashStep
			s := thrashingSample(r.reads)
			s.MemoryLimitBytes, s.MemoryUsageBytes = 4*testDeclaredBytes, 4*testDeclaredBytes
			return s, nil
		}
	}
	noReads := func(r *scriptedStatsRuntime) func() (ContainerStats, error) {
		return func() (ContainerStats, error) {
			r.reads += thrashStep
			s := thrashingSample(r.reads)
			s.BlockReadObserved = false
			return s, nil
		}
	}
	repeat := func(n int, s step) []step { return slices.Repeat([]step{s}, n) }
	samplesInEndWindow := int(MemoryPressureEndWindow / memoryPressureSampleInterval)
	for _, tc := range []struct {
		name   string
		steps  []step
		endErr error
		ends   int
	}{
		{"sustained thrash", repeat(samplesInEndWindow+1, thrash), nil, 1},
		{"no agent process to end", repeat(samplesInEndWindow+3, thrash), errors.New("exit status 1"), 3},
		{"rereads below the threshold", repeat(3*samplesInEndWindow, below), nil, 0},
		{"rereads under the limit", repeat(3*samplesInEndWindow, underLimit), nil, 0},
		{"pressure broken before the end window", slices.Concat(
			repeat(samplesInEndWindow-1, thrash), []step{below}, repeat(samplesInEndWindow-1, thrash)), nil, 0},
		{"failed read", slices.Concat(
			repeat(samplesInEndWindow-1, thrash), []step{failed}, repeat(samplesInEndWindow, thrash)), nil, 0},
		{"limit other than the declared size", repeat(3*samplesInEndWindow, otherLimit), nil, 0},
		{"reads not reported", repeat(3*samplesInEndWindow, noReads), nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := &scriptedStatsRuntime{endErr: tc.endErr}
			for _, s := range tc.steps {
				rt.samples = append(rt.samples, s(rt))
			}
			clock := &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
			cfg := testConfig()
			cfg.Now = clock.Now
			hs := testHandoffSpec()
			w := newThrashWatch(rt, cfg, hs, "agent")
			for range tc.steps {
				_ = clock.Sleep(t.Context(), memoryPressureSampleInterval)
				w.poll(t.Context())
			}
			wantEnded := tc.ends > 0 && tc.endErr == nil
			if ended, _ := w.endedWriter(); ended != wantEnded || rt.ends != tc.ends {
				t.Fatalf("ended = %v after %d end commands, want %v after %d", ended, rt.ends, wantEnded, tc.ends)
			}
			if cpu := w.latestCPU(); (cpu == nil) != wantEnded {
				t.Fatalf("latest CPU sample = %+v with ended %v, want one from every read until the writer ends", cpu, wantEnded)
			}
		})
	}
}

func TestStallWatchReportsMemoryPressureAsItsOwnState(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := start
	var mu sync.Mutex
	var got []StallReport
	cfg := testConfig()
	cfg.StallInterval = time.Hour
	cfg.Now = func() time.Time { return now }
	hs := testHandoffSpec()
	hs.Stall = func(_ context.Context, r StallReport) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
		return nil
	}
	lastByte := start
	w := newStallWatch(context.Background(), cfg, hs, func() time.Time { return lastByte })
	pressure := func(rate uint64) *MemoryPressure {
		return &MemoryPressure{Size: hs.Size, ReadBytesPerMinute: rate, Held: memoryPressureNoticeWindow}
	}
	for _, p := range []*MemoryPressure{nil, pressure(1), pressure(2), nil} {
		now = now.Add(time.Minute)
		lastByte = now
		w.poll(p, nil)
		w.calls.Wait()
	}
	w.finish()
	if len(got) != 2 || !got[0].Stalled || got[0].MemoryPressure == nil ||
		got[0].MemoryPressure.ReadBytesPerMinute != 1 || got[1].Stalled || got[1].MemoryPressure != nil {
		t.Fatalf("reports = %+v, want one pressure report then a clear", got)
	}
}
