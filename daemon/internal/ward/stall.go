package ward

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

type stallWatch struct {
	hook     func(context.Context, bool) error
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
	reported bool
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

func (w *stallWatch) poll() {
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
	stalled := w.now().Sub(heartbeat) >= w.interval
	if stalled == w.reported {
		return
	}
	w.inFlight = true
	w.calls.Go(func() {
		accepted := w.report(stalled)
		w.mu.Lock()
		defer w.mu.Unlock()
		if accepted {
			w.reported = stalled
		}
		w.inFlight = false
	})
}

func (w *stallWatch) finish() {
	if w == nil {
		return
	}
	w.calls.Wait()
	if w.reported {
		w.report(false)
	}
}

func (w *stallWatch) report(stalled bool) bool {
	ctx, cancel := context.WithTimeout(w.base, w.timeout)
	defer cancel()
	if err := w.hook(ctx, stalled); err != nil {
		if w.logger != nil {
			w.logger.Warn("ward stall report failed", "run", w.runID, "stalled", stalled, "error", err.Error())
		}
		return false
	}
	return true
}
