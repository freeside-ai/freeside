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

// hostPressureInterval is how often the daemon reads its own host's memory
// pressure. A named host's level arrives with its launcher's hello instead
// (hostObserver).
const hostPressureInterval = 10 * time.Second

// withholdsLaunches reports whether a reading holds new launches off its
// host: a level that isn't normal, or no level at all. A reading can only
// withhold (plan §5.4 Machine Capacity).
func withholdsLaunches(level *cordon.MemoryPressure) bool {
	return level == nil || !level.Normal()
}

// pressureLevel is a reading for the log.
func pressureLevel(level *cordon.MemoryPressure) string {
	if level == nil {
		return "unread"
	}
	return strconv.Itoa(int(*level))
}

// hostPressureWatcher keeps the daemon host's memory_pressure condition in
// line with its level, read every hostPressureInterval. A read that fails
// sets the condition, so placement never relies on a reading older than one
// interval. It stops and moves no launch.
type hostPressureWatcher struct {
	read   func() (cordon.MemoryPressure, error)
	store  hostConditionStore
	now    func() time.Time
	logger *slog.Logger
	cancel context.CancelFunc
	done   chan struct{}
}

// startHostPressureWatcher records the host's first reading and starts the
// loop on ctx, or fails when that reading can't be recorded: the condition an
// earlier daemon run left would then decide placement.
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

// Close stops the loop and waits for it. A nil watcher, which a daemon with
// no cordon on its own host has, closes nothing.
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

// observe reads the level once and records what it says.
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
