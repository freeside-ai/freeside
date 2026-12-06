package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const hostPressureInterval = 10 * time.Second

func withholdsLaunches(level *cordon.MemoryPressure) bool {
	return level == nil || !level.Normal()
}

func pressureLevel(level *cordon.MemoryPressure) string {
	if level == nil {
		return "unread"
	}
	return strconv.Itoa(int(*level))
}

type hostPressureWatcher struct {
	read   func() (cordon.MemoryPressure, error)
	store  hostConditionStore
	now    func() time.Time
	logger *slog.Logger
	cancel context.CancelFunc
	done   chan struct{}
}

func startHostPressureWatcher(
	ctx context.Context, st hostConditionStore, read func() (cordon.MemoryPressure, error), logger *slog.Logger,
) (*hostPressureWatcher, error) {
	w := &hostPressureWatcher{
		read: read, store: st, now: func() time.Time { return time.Now().UTC() },
		logger: logger, done: make(chan struct{}),
	}
	if err := w.observe(ctx); err != nil {
		return nil, fmt.Errorf("record the host's memory pressure: %w", err)
	}
	ctx, w.cancel = context.WithCancel(ctx)
	go func() {
		defer close(w.done)
		w.run(ctx)
	}()
	return w, nil
}

func (w *hostPressureWatcher) Close() {
	if w == nil {
		return
	}
	w.cancel()
	<-w.done
}

func (w *hostPressureWatcher) run(ctx context.Context) {
	ticker := time.NewTicker(hostPressureInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := w.observe(ctx); err != nil && ctx.Err() == nil {
			w.logger.Error("record the host's memory pressure", "host", string(domain.DaemonHostID), "error", err)
		}
	}
}

func (w *hostPressureWatcher) observe(ctx context.Context) error {
	var level *cordon.MemoryPressure
	read, readErr := w.read()
	if readErr == nil {
		level = &read
	}
	withhold := withholdsLaunches(level)
	changed, err := applyHostConditions(ctx, w.store, domain.DaemonHostID, w.now(),
		[]hostConditionWant{{domain.ExecutionHostMemoryPressure, withhold}})
	if err != nil {
		return err
	}
	switch {
	case len(changed) == 0:
	case withhold:
		w.logger.Warn("host takes no new cordoned launch: its memory pressure isn't normal",
			"host", string(domain.DaemonHostID), "memory_pressure", pressureLevel(level), "error", readErr)
	default:
		w.logger.Info("host's memory pressure is normal; it takes cordoned launches again",
			"host", string(domain.DaemonHostID), "memory_pressure", pressureLevel(level))
	}
	return nil
}
