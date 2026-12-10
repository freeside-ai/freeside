package ward

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

type StallReport struct {
	Stalled        bool
	MemoryPressure *MemoryPressure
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

func (w *stallWatch) poll(pressure *MemoryPressure) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.inFlight {
		return
	}
	heartbeat := w.started
	if last := w.lastByte(); last.After(heartbeat) {
		heartbeat = last
	}
	silent := w.now().Sub(heartbeat) >= w.interval
	next := StallReport{Stalled: silent || pressure != nil, MemoryPressure: pressure}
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
