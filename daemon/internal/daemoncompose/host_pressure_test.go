package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// TestHostPressureWatcherFollowsTheLevel: the first reading is recorded
// before the watcher starts, whatever an earlier daemon run left on the
// record, and each later one replaces it. A read that fails closes the host,
// and a reading that changes nothing opens no Write.
func TestHostPressureWatcherFollowsTheLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st := &countingStore{Store: storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})}
		pressured := func() bool {
			return slices.Contains(conditionsOf(t, st.Store, domain.DaemonHostID), domain.ExecutionHostMemoryPressure)
		}
		var (
			mu      sync.Mutex
			level   = cordon.MemoryPressure(2)
			readErr error
		)
		report := func(l cordon.MemoryPressure, err error) {
			mu.Lock()
			defer mu.Unlock()
			level, readErr = l, err
		}
		read := func() (cordon.MemoryPressure, error) {
			mu.Lock()
			defer mu.Unlock()
			return level, readErr
		}
		w, err := startHostPressureWatcher(ctx, st, read, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if !pressured() {
			t.Fatal("the first reading, level 2, left the host open")
		}
		// Halfway between reads, so no step lands on one.
		time.Sleep(hostPressureInterval / 2)
		for _, step := range []struct {
			name   string
			level  cordon.MemoryPressure
			err    error
			closed bool
			writes int32
		}{
			{"still 2", 2, nil, true, 0},
			{"normal", 1, nil, false, 1},
			{"still normal", 1, nil, false, 0},
			{"a failed read", 1, errors.New("no such sysctl"), true, 1},
			{"readable again", 1, nil, false, 1},
			{"a level the kernel doesn't define", 0, nil, true, 1},
			{"critical", 4, nil, true, 0},
			{"normal at the end", 1, nil, false, 1},
		} {
			before := st.writes.Load()
			report(step.level, step.err)
			time.Sleep(hostPressureInterval)
			synctest.Wait()
			if got, writes := pressured(), st.writes.Load()-before; got != step.closed || writes != step.writes {
				t.Fatalf("%s: closed %t in %d writes, want %t in %d", step.name, got, writes, step.closed, step.writes)
			}
		}
		w.Close()
		report(2, nil)
		time.Sleep(2 * hostPressureInterval)
		if pressured() {
			t.Fatal("a closed watcher still reads the level")
		}

		// The next daemon run's first reading decides, not what this one left.
		report(1, errors.New("no such sysctl"))
		w, err = startHostPressureWatcher(ctx, st, read, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		w.Close()
		if !pressured() {
			t.Fatal("a first reading that failed left the host open")
		}
	})
}

// TestHostPressureWatcherNeedsItsFirstReadingRecorded: a watcher that can't
// record its first reading fails, so the composition never runs on what an
// earlier daemon run left. A nil watcher closes nothing.
func TestHostPressureWatcherNeedsItsFirstReadingRecorded(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if w, err := startHostPressureWatcher(ctx, st,
		func() (cordon.MemoryPressure, error) { return 2, nil }, slog.New(slog.DiscardHandler)); err == nil || w != nil {
		t.Fatalf("startHostPressureWatcher = %v, %v; want the write's failure", w, err)
	}
	(*hostPressureWatcher)(nil).Close()
}
