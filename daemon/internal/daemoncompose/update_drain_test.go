package daemoncompose

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func newDrainTestStore(t *testing.T) (*store.Store, engine.UpdateDrain) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	return st, engine.UpdateDrain{
		Store: st,
		Build: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Now:   func() time.Time { return time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC) },
	}
}

func TestProbeUnlessDrainingStartsNoProbeWhileDraining(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, drain := newDrainTestStore(t)
	running := engine.NewRunningWork()
	var probe CredentialIntegrityProbe = func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		return nil, nil
	}

	if got, end, err := ProbeUnlessDraining(ctx, st, running, nil, nil); got != nil || err != nil {
		t.Fatalf("no probe configured = %v, %v; want none", got != nil, err)
	} else {
		end()
	}
	got, end, err := ProbeUnlessDraining(ctx, st, running, probe, nil)
	if got == nil || err != nil {
		t.Fatalf("no drain: probe = %v, %v; want the probe", got != nil, err)
	}
	if counts := running.Counts(); counts[domain.RestartBlockerProbe] != 1 {
		t.Fatalf("counts = %v, want one probe", counts)
	}
	end()

	if _, err := drain.Request(ctx); err != nil {
		t.Fatal(err)
	}
	got, end, err = ProbeUnlessDraining(ctx, st, running, probe, nil)
	if got != nil || err != nil {
		t.Fatalf("draining: probe = %v, %v; want none", got != nil, err)
	}
	end()
	if counts := running.Counts(); len(counts) != 0 {
		t.Fatalf("counts = %v, want none", counts)
	}
}

func TestProbeUnlessDrainingStartsNoProbeWhilePaused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := newDrainTestStore(t)
	running := engine.NewRunningWork()
	var probe CredentialIntegrityProbe = func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		return nil, nil
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: domain.InstanceSectionExecutionPause, Value: json.RawMessage(`{"state":"requested"}`),
			SetBy: "cli:operator",
		}, time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, end, err := ProbeUnlessDraining(ctx, st, running, probe, nil)
	if got != nil || err != nil {
		t.Fatalf("paused: probe = %v, %v; want none", got != nil, err)
	}
	end()
	if counts := running.Counts(); len(counts) != 0 {
		t.Fatalf("counts = %v, want none", counts)
	}
}

type signalWriter struct {
	want string
	seen chan struct{}
	once sync.Once
}

func (w *signalWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

func TestModelDiscoveryWaitsOutAnUpdateDrain(t *testing.T) {
	t.Parallel()
	st, drain := newDrainTestStore(t)
	if _, err := drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	waiting := &signalWriter{want: "model discovery waits", seen: make(chan struct{})}
	running := engine.NewRunningWork()
	hold := make(chan struct{})
	refresh := modelCatalogRefresh{
		store: st, logger: slog.New(slog.NewTextHandler(waiting, nil)), running: running,
		settled: sync.OnceFunc(func() { close(hold) }),
	}
	type begun struct {
		end func()
		ok  bool
	}
	result := make(chan begun, 1)
	go func() {
		_, end, ok := refresh.beginProbe(t.Context(), modelCatalogTarget{enrollment: "enroll-1", generation: 1})
		result <- begun{end, ok}
	}()
	<-waiting.seen
	if counts := running.Counts(); len(counts) != 0 {
		t.Fatalf("a waiting probe counted %v", counts)
	}
	select {
	case <-hold:
	default:
		t.Fatal("a probe waiting on the drain kept the dispatch hold")
	}
	if _, err := drain.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := <-result
	if !got.ok {
		t.Fatal("the probe gave up after the lift")
	}
	if counts := running.Counts(); counts[domain.RestartBlockerProbe] != 1 {
		t.Fatalf("counts = %v, want one probe", counts)
	}
	got.end()

	if _, err := drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, ok := refresh.beginProbe(ctx, modelCatalogTarget{}); ok {
		t.Fatal("a canceled wait started a probe")
	}
}

func TestDrainInterruptsSlowCredentialIntegrityAndModelDiscoveryProbesWithinFiveSeconds(t *testing.T) {
	t.Parallel()
	t.Run("credential-integrity-probe", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			st, drain := newDrainTestStore(t)
			running := engine.NewRunningWork()

			started := make(chan struct{})
			canceled := make(chan struct{})
			release := make(chan struct{})
			var probe CredentialIntegrityProbe = func(probeCtx context.Context) ([]operations.CredentialIntegrityOutcome, error) {
				close(started)
				<-probeCtx.Done()
				close(canceled)
				select {
				case <-time.After(10 * time.Second):
				case <-release:
				}
				return []operations.CredentialIntegrityOutcome{{EnrollmentID: "enroll-1", CorruptionChecked: true}}, nil
			}
			passProbe, endProbe, err := ProbeUnlessDraining(ctx, st, running, probe, nil)
			if err != nil || passProbe == nil {
				t.Fatalf("ProbeUnlessDraining = %v, %v", passProbe != nil, err)
			}

			replayCh := make(chan CredentialIntegrityProbe, 1)
			go func() {
				defer endProbe()
				replayCh <- passProbe.RunOnce(ctx)
			}()
			<-started
			if counts := running.Counts(); counts[domain.RestartBlockerProbe] != 1 {
				t.Fatalf("counts during probe = %v, want 1 probe", counts)
			}

			start := time.Now()
			if _, err := drain.Request(ctx); err != nil {
				t.Fatal(err)
			}
			running.Interrupt()
			<-canceled
			if elapsed := time.Since(start); elapsed >= 5*time.Second {
				t.Fatalf("readiness took %v after drain interrupt, want < 5s", elapsed)
			}
			if counts := running.Counts(); len(counts) != 0 {
				t.Fatalf("counts immediately after interrupt = %v, want empty", counts)
			}
			close(release)
			replay := <-replayCh
			if replay != nil {
				t.Fatal("interrupted credential-integrity probe returned a non-nil replay")
			}

			if _, err := drain.Cancel(ctx); err != nil {
				t.Fatal(err)
			}
			running.ClearInterrupt()
			cleanProbe, cleanEnd, err := ProbeUnlessDraining(ctx, st, running, func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
				return []operations.CredentialIntegrityOutcome{{EnrollmentID: "enroll-1"}}, nil
			}, nil)
			if err != nil || cleanProbe == nil {
				t.Fatalf("ProbeUnlessDraining after cancel = %v, %v", cleanProbe != nil, err)
			}
			replay = cleanProbe.RunOnce(ctx)
			cleanEnd()
			if replay == nil {
				t.Fatal("probe did not repeat cleanly after drain cancel")
			}
		})
	})

	t.Run("model-discovery", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			st, drain := newDrainTestStore(t)
			at := time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)
			seedUsageEnrollment(t, st, "auth-codex", "enroll-codex", "pool-codex", domain.HarnessClientCodexCLI, at)
			if _, err := RecordModelCatalog(ctx, st, discoveredReport("gpt-5.2"), "enroll-codex", func() time.Time { return at }); err != nil {
				t.Fatal(err)
			}
			running := engine.NewRunningWork()

			started := make(chan struct{})
			canceled := make(chan struct{})
			release := make(chan struct{})
			var calls int
			refresh := modelCatalogRefresh{
				store: st, running: running, now: func() time.Time { return at.Add(time.Hour) },
				logger: slog.New(slog.DiscardHandler),
				discoverCodexOnHost: func(probeCtx context.Context, _ domain.ClientEnrollmentID, _ int) (runnerio.ModelReport, error) {
					calls++
					if calls == 1 {
						close(started)
						<-probeCtx.Done()
						close(canceled)
						select {
						case <-time.After(10 * time.Second):
						case <-release:
						}
						return runnerio.ModelReport{}, probeCtx.Err()
					}
					return discoveredReport("gpt-5.3"), nil
				},
			}

			done := make(chan struct{})
			go func() {
				refresh.run(ctx)
				close(done)
			}()
			<-started
			if counts := running.Counts(); counts[domain.RestartBlockerProbe] != 1 {
				t.Fatalf("counts during model discovery = %v, want 1 probe", counts)
			}

			start := time.Now()
			if _, err := drain.Request(ctx); err != nil {
				t.Fatal(err)
			}
			running.Interrupt()
			<-canceled
			if elapsed := time.Since(start); elapsed >= 5*time.Second {
				t.Fatalf("readiness took %v after drain interrupt, want < 5s", elapsed)
			}
			if counts := running.Counts(); len(counts) != 0 {
				t.Fatalf("counts immediately after interrupt = %v, want empty", counts)
			}
			close(release)
			synctest.Wait()
			catalog, err := readModelCatalog(t, st, "enroll-codex")
			if err != nil || len(catalog.Models) != 1 || catalog.Models[0].ID != "gpt-5.2" {
				t.Fatalf("catalog after interrupted discovery = %+v, %v; want prior catalog preserved", catalog, err)
			}

			if _, err := drain.Cancel(ctx); err != nil {
				t.Fatal(err)
			}
			running.ClearInterrupt()
			<-done
			catalog, err = readModelCatalog(t, st, "enroll-codex")
			if err != nil || len(catalog.Models) != 1 || catalog.Models[0].ID != "gpt-5.3" {
				t.Fatalf("catalog after drain cancel retry = %+v, %v; want updated catalog", catalog, err)
			}
		})
	})
}
