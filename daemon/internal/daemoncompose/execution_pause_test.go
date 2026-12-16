package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var pauseEpoch = time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)

func openPauseStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
}

func requirePauseState(t *testing.T, st *store.Store, want domain.ExecutionPauseState) {
	t.Helper()
	pause, err := ReadExecutionPause(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" {
		if pause != nil {
			t.Fatalf("pause = %+v, want none", pause)
		}
		return
	}
	if pause == nil || pause.State != want {
		t.Fatalf("pause = %+v, want %s", pause, want)
	}
}

func pauseCards(t *testing.T, st *store.Store, prefix, code string) (open, concluded int) {
	t.Helper()
	ctx := t.Context()
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		for _, snapshot := range items {
			item := snapshot.Value
			if !strings.HasPrefix(string(item.ID), prefix) {
				continue
			}
			if item.HealthDiagnostic == nil || item.HealthDiagnostic.Code != code ||
				*item.Posture != domain.HealthPostureAdvisory {
				t.Errorf("pause card %s: diagnostic %+v, posture %s", item.ID, item.HealthDiagnostic, *item.Posture)
			}
			if item.Status == domain.StatusOpen {
				open++
			} else {
				concluded++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return open, concluded
}

func TestExecutionPauseRequestAndResume(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openPauseStore(t)
	for range 2 {
		if err := RequestExecutionPause(ctx, st, "cli:operator", pauseEpoch); err != nil {
			t.Fatal(err)
		}
		requirePauseState(t, st, domain.ExecutionPauseRequested)
		if open, concluded := pauseCards(t, st, executionPauseItemPrefix, executionPauseCode); open != 1 || concluded != 0 {
			t.Fatalf("cards: %d open, %d concluded; want 1 open", open, concluded)
		}
	}
	if released, err := releaseExecutionPause(ctx, st, pauseEpoch); err != nil || !released {
		t.Fatalf("release = %t, %v", released, err)
	}
	if err := RequestExecutionPause(ctx, st, "cli:operator", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	requirePauseState(t, st, domain.ExecutionPauseReleased)

	if cleared, err := ResumeExecution(ctx, st, "cli:operator", pauseEpoch); err != nil || !cleared {
		t.Fatalf("resume = %t, %v; want cleared", cleared, err)
	}
	requirePauseState(t, st, "")
	if open, concluded := pauseCards(t, st, executionPauseItemPrefix, executionPauseCode); open != 0 || concluded != 1 {
		t.Fatalf("cards after resume: %d open, %d concluded; want 1 concluded", open, concluded)
	}
	if cleared, err := ResumeExecution(ctx, st, "cli:operator", pauseEpoch); err != nil || cleared {
		t.Fatalf("second resume = %t, %v; want nothing cleared", cleared, err)
	}
	if released, err := releaseExecutionPause(ctx, st, pauseEpoch); err != nil || released {
		t.Fatalf("release after resume = %t, %v; want none", released, err)
	}
	requirePauseState(t, st, "")
}

func TestExecutionPauseResumeRestartsOnlyADriverlessDaemon(t *testing.T) {
	t.Parallel()
	for _, executes := range []bool{true, false} {
		st := openPauseStore(t)
		if err := RequestExecutionPause(t.Context(), st, "cli:operator", pauseEpoch); err != nil {
			t.Fatal(err)
		}
		restarts := 0
		control := &ExecutionPauseControl{
			store: st,
			readiness: func(context.Context) (signet.RestartReadinessResponse, error) {
				return signet.RestartReadinessResponse{
					Blockers: []domain.RestartBlocker{{Kind: domain.AllRestartBlockerKinds[0], Count: 1}},
				}, nil
			},
			restart: func() { restarts++ },
			now:     func() time.Time { return pauseEpoch }, composes: executes, checks: &startChecks{},
		}
		status, err := control.Resume(t.Context(), "cli:operator")
		if err != nil {
			t.Fatal(err)
		}
		requirePauseState(t, st, "")
		wantRestarts := 1
		if executes {
			wantRestarts = 0
		}
		if status.Executes != executes || status.Restarting != !executes || restarts != wantRestarts {
			t.Fatalf("executes %t: status %+v, %d restarts; want %d", executes, status, restarts, wantRestarts)
		}
	}
}

func TestExecutionPauseWaiterReleasesOnceNothingRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := openPauseStore(t)
		var mu sync.Mutex
		var blockers []domain.RestartBlocker
		setBlockers := func(b []domain.RestartBlocker) {
			mu.Lock()
			defer mu.Unlock()
			blockers = b
		}
		var restarts atomic.Int32
		waiter := executionPauseWaiter{
			store: st,
			readiness: func(context.Context) (signet.RestartReadinessResponse, error) {
				mu.Lock()
				defer mu.Unlock()
				return signet.RestartReadinessResponse{Blockers: blockers}, nil
			},
			restart:   func() { restarts.Add(1) },
			leaseRoot: t.TempDir(), now: time.Now, logger: slog.New(slog.DiscardHandler),
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- waiter.run(ctx) }()

		synctest.Sleep(executionPauseInterval + time.Second)
		requirePauseState(t, st, "")
		if err := RequestExecutionPause(ctx, st, "cli:operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, kind := range domain.AllRestartBlockerKinds {
			setBlockers([]domain.RestartBlocker{{Kind: kind, Count: 1}})
			synctest.Sleep(executionPauseInterval)
			requirePauseState(t, st, domain.ExecutionPauseRequested)
			if restarts.Load() != 0 {
				t.Fatalf("%s counted: restart requested", kind)
			}
		}
		setBlockers(nil)
		synctest.Sleep(executionPauseInterval)
		requirePauseState(t, st, domain.ExecutionPauseReleased)
		if got := restarts.Load(); got != 1 {
			t.Fatalf("restarts = %d, want 1", got)
		}
		synctest.Sleep(3 * executionPauseInterval)
		if got := restarts.Load(); got != 1 {
			t.Fatalf("restarts after the release = %d, want 1", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("waiter = %v, want nil on cancel", err)
		}
	})
}

func TestExecutionPauseWaiterRaisesTheUnusedCard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		st := openPauseStore(t)
		if err := RequestExecutionPause(ctx, st, "cli:operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		if released, err := releaseExecutionPause(ctx, st, time.Now()); err != nil || !released {
			t.Fatalf("release = %t, %v", released, err)
		}
		stateDir, leaseRoot := gateDirs(t)
		manifest := filepath.Join(leaseRoot, "production-rig.json")
		var restarts atomic.Int32
		waiter := executionPauseWaiter{
			store: st,
			readiness: func(context.Context) (signet.RestartReadinessResponse, error) {
				return signet.RestartReadinessResponse{}, nil
			},
			restart:   func() { restarts.Add(1) },
			leaseRoot: leaseRoot, stateDir: stateDir, now: time.Now, logger: slog.New(slog.DiscardHandler),
		}
		done := make(chan error, 1)
		go func() { done <- waiter.run(ctx) }()
		requireUnused := func(step string, wantOpen, wantConcluded int) {
			t.Helper()
			synctest.Wait()
			open, concluded := pauseCards(t, st, unusedExecutionPauseItemPrefix, unusedExecutionPauseCode)
			if open != wantOpen || concluded != wantConcluded {
				t.Fatalf("%s: %d open, %d concluded; want %d open, %d concluded",
					step, open, concluded, wantOpen, wantConcluded)
			}
		}

		synctest.Sleep(executionPauseUnusedAfter - time.Second)
		requireUnused("just short of the hour", 0, 0)
		synctest.Sleep(executionPauseInterval)
		requireUnused("at the hour", 1, 0)

		if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(executionPauseInterval)
		requireUnused("with a lease", 0, 1)
		if err := os.Remove(manifest); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(executionPauseUnusedAfter - executionPauseInterval)
		requireUnused("an hour after the lease was last seen, less a tick", 0, 1)
		synctest.Sleep(executionPauseInterval)
		requireUnused("an hour after the lease was last seen", 1, 1)

		deputyLock, err := publish.AcquireAuthorityWriterLock(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(executionPauseInterval)
		requireUnused("with a deputy holding the App authority writer lock", 0, 2)
		synctest.Sleep(2 * executionPauseUnusedAfter)
		requireUnused("while the deputy still holds the writer lock past an hour", 0, 2)
		if err := deputyLock.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(executionPauseUnusedAfter - executionPauseInterval)
		requireUnused("an hour after the writer lock was released, less a tick", 0, 2)
		synctest.Sleep(executionPauseInterval)
		requireUnused("an hour after the writer lock was released", 1, 2)

		if _, err := ResumeExecution(ctx, st, "cli:operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(executionPauseUnusedAfter + executionPauseInterval)
		requireUnused("after resume", 0, 3)
		if got := restarts.Load(); got != 0 {
			t.Fatalf("restarts = %d, want none", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("waiter = %v, want nil on cancel", err)
		}
	})
}

func TestExecutionPauseWaiterRetriesFreedAuthority(t *testing.T) {
	t.Parallel()
	newWaiter := func(
		st *store.Store, leaseRoot, retryStateDir string, restarts *atomic.Int32, logger *slog.Logger,
	) executionPauseWaiter {
		if logger == nil {
			logger = slog.New(slog.DiscardHandler)
		}
		return executionPauseWaiter{
			store: st,
			readiness: func(context.Context) (signet.RestartReadinessResponse, error) {
				return signet.RestartReadinessResponse{}, nil
			},
			restart:       func() { restarts.Add(1) },
			leaseRoot:     leaseRoot,
			stateDir:      retryStateDir,
			retryStateDir: retryStateDir,
			now:           time.Now,
			logger:        logger,
		}
	}

	t.Run("lock held then freed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			stateDir, leaseRoot := gateDirs(t)
			holder, err := publish.AcquireAuthorityWriterLock(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Close() }()

			var restarts atomic.Int32
			var logs bytes.Buffer
			waiter := newWaiter(st, leaseRoot, stateDir, &restarts,
				slog.New(slog.NewTextHandler(&logs, nil)))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Sleep(2 * executionPauseInterval)
			if got := restarts.Load(); got != 0 {
				t.Fatalf("while lock held: restarts = %d, want 0", got)
			}
			if err := holder.Close(); err != nil {
				t.Fatal(err)
			}
			synctest.Sleep(executionPauseInterval)
			if got := restarts.Load(); got != 1 {
				t.Fatalf("after lock freed: restarts = %d, want 1", got)
			}
			requireLockFree(t, stateDir)
			synctest.Sleep(3 * executionPauseInterval)
			if got := restarts.Load(); got != 1 {
				t.Fatalf("after extra ticks: restarts = %d, want 1", got)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
			if !strings.Contains(logs.String(), "restarting to retry execution") {
				t.Fatalf("logs %q do not record the retry restart", logs.String())
			}
		})
	})

	t.Run("manifest holds back free lock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			stateDir, leaseRoot := gateDirs(t)
			lease, err := acquireGateTestRig(leaseRoot, os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lease.Close() }()

			var restarts atomic.Int32
			waiter := newWaiter(st, leaseRoot, stateDir, &restarts, nil)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Sleep(2 * executionPauseInterval)
			if got := restarts.Load(); got != 0 {
				t.Fatalf("with manifest present: restarts = %d, want 0", got)
			}
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			synctest.Sleep(executionPauseInterval)
			if got := restarts.Load(); got != 1 {
				t.Fatalf("after manifest removed: restarts = %d, want 1", got)
			}
			requireLockFree(t, stateDir)
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
		})
	})

	t.Run("pause wins over free lock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			stateDir, leaseRoot := gateDirs(t)
			if err := RequestExecutionPause(t.Context(), st, "cli:operator", time.Now()); err != nil {
				t.Fatal(err)
			}

			var restarts atomic.Int32
			var logs bytes.Buffer
			waiter := newWaiter(st, leaseRoot, stateDir, &restarts,
				slog.New(slog.NewTextHandler(&logs, nil)))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Wait()
			requirePauseState(t, st, domain.ExecutionPauseReleased)
			if got := restarts.Load(); got != 1 {
				t.Fatalf("restarts = %d, want 1", got)
			}
			requireLockFree(t, stateDir)
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
			if !strings.Contains(logs.String(), "execution pause released") {
				t.Fatalf("logs %q do not record the pause release", logs.String())
			}
		})
	})

	t.Run("blocked requested pause holds back free lock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			stateDir, leaseRoot := gateDirs(t)
			if err := RequestExecutionPause(t.Context(), st, "cli:operator", time.Now()); err != nil {
				t.Fatal(err)
			}

			var restarts atomic.Int32
			waiter := newWaiter(st, leaseRoot, stateDir, &restarts, nil)
			waiter.readiness = func(context.Context) (signet.RestartReadinessResponse, error) {
				return signet.RestartReadinessResponse{
					Blockers: []domain.RestartBlocker{{Kind: domain.AllRestartBlockerKinds[0], Count: 1}},
				}, nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Sleep(2 * executionPauseInterval)
			requirePauseState(t, st, domain.ExecutionPauseRequested)
			if got := restarts.Load(); got != 0 {
				t.Fatalf("with blocked pause: restarts = %d, want 0", got)
			}
			requireLockFree(t, stateDir)
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
		})
	})

	t.Run("released pause never retries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			stateDir, leaseRoot := gateDirs(t)
			if err := RequestExecutionPause(t.Context(), st, "cli:operator", time.Now()); err != nil {
				t.Fatal(err)
			}
			if released, err := releaseExecutionPause(t.Context(), st, time.Now()); err != nil || !released {
				t.Fatalf("release = %t, %v", released, err)
			}

			var restarts atomic.Int32
			waiter := newWaiter(st, leaseRoot, stateDir, &restarts, nil)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Sleep(2 * executionPauseInterval)
			if got := restarts.Load(); got != 0 {
				t.Fatalf("with pause released: restarts = %d, want 0", got)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
		})
	})

	t.Run("empty retry state dir never retries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			_, leaseRoot := gateDirs(t)

			var restarts atomic.Int32
			var logs bytes.Buffer
			waiter := newWaiter(st, leaseRoot, "", &restarts,
				slog.New(slog.NewTextHandler(&logs, nil)))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Sleep(2 * executionPauseInterval)
			if got := restarts.Load(); got != 0 {
				t.Fatalf("with retry off: restarts = %d, want 0", got)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
			if strings.Contains(logs.String(), "app authority retry") {
				t.Fatalf("logs %q recorded a retry check with retry off", logs.String())
			}
		})
	})

	t.Run("check error warns and keeps running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := openPauseStore(t)
			stateDir, leaseRoot := gateDirs(t)
			missingDir := filepath.Join(stateDir, "missing")

			var restarts atomic.Int32
			var logs bytes.Buffer
			waiter := newWaiter(st, leaseRoot, missingDir, &restarts,
				slog.New(slog.NewTextHandler(&logs, nil)))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- waiter.run(ctx) }()

			synctest.Sleep(2 * executionPauseInterval)
			if got := restarts.Load(); got != 0 {
				t.Fatalf("with missing state dir: restarts = %d, want 0", got)
			}
			select {
			case err := <-done:
				t.Fatalf("waiter exited early on check error: %v", err)
			default:
			}
			if err := os.Mkdir(missingDir, 0o700); err != nil {
				t.Fatal(err)
			}
			synctest.Sleep(executionPauseInterval)
			if got := restarts.Load(); got != 1 {
				t.Fatalf("after state dir restored: restarts = %d, want 1", got)
			}
			requireLockFree(t, missingDir)
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("waiter = %v, want nil on cancel", err)
			}
			if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "app authority retry") {
				t.Fatalf("logs %q do not record the check warning", logs.String())
			}
		})
	})
}

func releasedPause(t *testing.T, st *store.Store) {
	t.Helper()
	if err := RequestExecutionPause(t.Context(), st, "cli:operator", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if released, err := releaseExecutionPause(t.Context(), st, pauseEpoch); err != nil || !released {
		t.Fatalf("release = %t, %v", released, err)
	}
}

func TestResumeConcludesTheUnusedPauseCardThePauseCardPrefixMisses(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	releasedPause(t, st)
	if err := syncUnusedPauseCard(t.Context(), st, true, "", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	var pauseOnly []domain.AttentionItem
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		pauseOnly, err = openPauseCards(t.Context(), tx, executionPauseItemPrefix)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(pauseOnly) != 1 {
		t.Fatalf("pause card prefix matches %d open cards, want only the pause card", len(pauseOnly))
	}
	if _, err := ResumeExecution(t.Context(), st, "cli:operator", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if open, concluded := pauseCards(t, st, unusedExecutionPauseItemPrefix, unusedExecutionPauseCode); open != 0 || concluded != 1 {
		t.Fatalf("unused-pause cards after resume: %d open, %d concluded; want 0 open, 1 concluded", open, concluded)
	}
}

func TestUnusedPauseCardNeedsAReleasedPause(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	if err := RequestExecutionPause(t.Context(), st, "cli:operator", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := syncUnusedPauseCard(t.Context(), st, true, "", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if open, _ := pauseCards(t, st, unusedExecutionPauseItemPrefix, unusedExecutionPauseCode); open != 0 {
		t.Fatalf("unused-pause cards beside a requested pause = %d, want none", open)
	}
}

func TestExecutionPauseWaiterStopsOnAFailedRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := openPauseStore(t)
		if err := RequestExecutionPause(t.Context(), st, "cli:operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		readErr := errors.New("readiness unavailable")
		waiter := executionPauseWaiter{
			store: st,
			readiness: func(context.Context) (signet.RestartReadinessResponse, error) {
				return signet.RestartReadinessResponse{}, readErr
			},
			restart:   func() { t.Error("restart requested after a failed read") },
			leaseRoot: t.TempDir(), now: time.Now, logger: slog.New(slog.DiscardHandler),
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := waiter.run(ctx); !errors.Is(err, readErr) {
			t.Fatalf("run = %v, want the readiness error", err)
		}
	})
}

func TestExecutionPauseWaiterServesOnWhenTheLeaseRootIsUnreadable(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	releasedPause(t, st)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	waiter := executionPauseWaiter{
		store:     st,
		stateDir:  t.TempDir(),
		leaseRoot: filepath.Join(file, "below"),
		now:       func() time.Time { return pauseEpoch.Add(2 * executionPauseUnusedAfter) },
		logger:    slog.New(slog.NewTextHandler(&log, nil)),
	}
	leaseSeen := pauseEpoch
	if message, err := waiter.step(t.Context(), &leaseSeen); err != nil || message != "" {
		t.Fatalf("step = %q, %v; want no restart and no error", message, err)
	}
	if !strings.Contains(log.String(), "cannot check whether the App authority is in use") {
		t.Fatalf("log = %q, want the authority-check warning", log.String())
	}
	if open, _ := pauseCards(t, st, unusedExecutionPauseItemPrefix, unusedExecutionPauseCode); open != 0 {
		t.Fatalf("unused-pause cards = %d, want the card left as it was", open)
	}
}

func takeCordonRefreshPause(t *testing.T, st *store.Store) int {
	t.Helper()
	var owned int
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		owned, err = RequestCordonRefreshPause(t.Context(), tx, "cli:operator", pauseEpoch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return owned
}

func TestResumeOwnedExecutionClearsOnlyThePauseItTook(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	st := openPauseStore(t)
	owned := takeCordonRefreshPause(t, st)
	if released, err := releaseExecutionPause(ctx, st, pauseEpoch); err != nil || !released {
		t.Fatalf("release = %t, %v", released, err)
	}
	if err := ResumeOwnedExecution(ctx, st, "cli:operator", pauseEpoch, owned); err != nil {
		t.Fatalf("resume of the refresh's own released pause: %v", err)
	}
	requirePauseState(t, st, "")

	owned = takeCordonRefreshPause(t, st)
	if released, err := releaseExecutionPause(ctx, st, pauseEpoch); err != nil || !released {
		t.Fatalf("release = %t, %v", released, err)
	}
	if err := RequestExecutionPause(ctx, st, "cli:operator", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := ResumeOwnedExecution(ctx, st, "cli:operator", pauseEpoch, owned); !errors.Is(err, ErrExecutionPauseNotOwned) {
		t.Fatalf("resume after the operator claimed the released pause = %v", err)
	}
	requirePauseState(t, st, domain.ExecutionPauseReleased)

	st = openPauseStore(t)
	owned = takeCordonRefreshPause(t, st)
	if _, err := ResumeExecution(ctx, st, "cli:operator", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := RequestExecutionPause(ctx, st, "cli:deputy", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := ResumeOwnedExecution(ctx, st, "cli:operator", pauseEpoch, owned); !errors.Is(err, ErrExecutionPauseNotOwned) {
		t.Fatalf("resume over an intervening pause = %v, want ErrExecutionPauseNotOwned", err)
	}
	requirePauseState(t, st, domain.ExecutionPauseRequested)

	st = openPauseStore(t)
	if err := RequestExecutionPause(ctx, st, "cli:deputy", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := ResumeOwnedExecution(ctx, st, "cli:operator", pauseEpoch, 0); !errors.Is(err, ErrExecutionPauseNotOwned) {
		t.Fatalf("restart without a pause of its own over a pre-existing pause = %v, want ErrExecutionPauseNotOwned", err)
	}
	requirePauseState(t, st, domain.ExecutionPauseRequested)
	if _, err := ResumeExecution(ctx, st, "cli:deputy", pauseEpoch); err != nil {
		t.Fatal(err)
	}
	if err := ResumeOwnedExecution(ctx, st, "cli:operator", pauseEpoch, 0); err != nil {
		t.Fatalf("restart without a pause once none is in force: %v", err)
	}
}
