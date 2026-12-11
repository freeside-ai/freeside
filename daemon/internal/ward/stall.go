package ward

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"
)

type StallReport struct {
	Stalled        bool
	MemoryPressure *MemoryPressure
	Silence        *WriterSilence
}

type WriterSilence struct {
	CPU  time.Duration
	Over time.Duration
}

const maxCPUUsec = uint64(math.MaxInt64 / int64(time.Microsecond))

func (base *cpuSample) silenceUntil(latest *cpuSample) *WriterSilence {
	if base == nil || latest == nil || !latest.at.After(base.at) || latest.usec < base.usec {
		return nil
	}
	used := latest.usec - base.usec
	if used > maxCPUUsec {
		return nil
	}
	return &WriterSilence{
		CPU:  time.Duration(used) * time.Microsecond,
		Over: latest.at.Sub(base.at),
	}
}

func (r StallReport) sameState(other StallReport) bool {
	return r.Stalled == other.Stalled && (r.MemoryPressure == nil) == (other.MemoryPressure == nil)
}

type stallWatch struct {
	hook     func(context.Context, StallReport) error
	interval time.Duration
	started  time.Time
	now      func() time.Time
	lastByte func() time.Time
	base     context.Context
	timeout  time.Duration
	logger   *slog.Logger
	runID    string

	calls    sync.WaitGroup
	mu       sync.Mutex
	reported StallReport
	inFlight bool
	cpuBase  *cpuSample
}

func newStallWatch(ctx context.Context, cfg Config, hs HandoffSpec, lastByte func() time.Time) *stallWatch {
	if hs.Stall == nil {
		return nil
	}
	return &stallWatch{
		hook:     hs.Stall,
		interval: cfg.StallInterval,
		started:  cfg.Now(),
		now:      cfg.Now,
		lastByte: lastByte,
		base:     context.WithoutCancel(ctx),
		timeout:  cfg.TeardownTimeout,
		logger:   cfg.Logger,
		runID:    hs.RunID,
	}
}

func (w *stallWatch) poll(pressure *MemoryPressure, cpu *cpuSample) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	heartbeat := w.started
	if last := w.lastByte(); last.After(heartbeat) {
		heartbeat = last
	}
	if w.cpuBase != nil && w.cpuBase.at.Before(heartbeat) {
		w.cpuBase = nil
	}
	if w.cpuBase == nil && cpu != nil && !cpu.at.Before(heartbeat) {
		w.cpuBase = cpu
	}
	if w.inFlight {
		return
	}
	silent := w.now().Sub(heartbeat) >= w.interval
	next := StallReport{Stalled: silent || pressure != nil, MemoryPressure: pressure}
	if silent && pressure == nil {
		next.Silence = w.cpuBase.silenceUntil(cpu)
	}
	if next.sameState(w.reported) {
		return
	}
	w.inFlight = true
	w.calls.Go(func() {
		accepted := w.report(next)
		w.mu.Lock()
		defer w.mu.Unlock()
		if accepted {
			w.reported = next
		}
		w.inFlight = false
	})
}

func (w *stallWatch) finish() {
	if w == nil {
		return
	}
	w.calls.Wait()
	if w.reported.Stalled {
		w.report(StallReport{})
	}
}

func (w *stallWatch) report(report StallReport) bool {
	ctx, cancel := context.WithTimeout(w.base, w.timeout)
	defer cancel()
	if err := w.hook(ctx, report); err != nil {
		if w.logger != nil {
			w.logger.Warn("ward stall report failed", "run", w.runID, "stalled", report.Stalled,
				"memory_pressure", report.MemoryPressure != nil, "error", err.Error())
		}
		return false
	}
	return true
}
