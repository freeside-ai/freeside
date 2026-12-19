package daemoncompose

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

func TestContainersStayOnUntilNoWardWorkIsLeft(t *testing.T) {
	t.Parallel()
	const project = domain.ProjectID("project-gadgets")
	review := func(class domain.RunnerBackendClass) func(*testing.T, *store.Store, *ClaudeDriverConfig) {
		return func(t *testing.T, st *store.Store, _ *ClaudeDriverConfig) {
			admission := fake.ReviewAdmission(domain.RoleReviewer, "run-1", "review-1")
			if class != "" {
				admission.RunnerClass, admission.ExecutionHostID = class, domain.DaemonHostID
			}
			if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
				if err := tx.PutRun(t.Context(), domain.Run{
					ID: "run-1", ProjectID: project, SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
				}); err != nil {
					return err
				}
				return tx.PutReviewAdmission(t.Context(), admission)
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	journal := func(record func(*testing.T, *store.InternalTx) error) func(*testing.T, *store.Store, *ClaudeDriverConfig) {
		return func(t *testing.T, st *store.Store, _ *ClaudeDriverConfig) {
			if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error { return record(t, tx) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	intent, closed := []byte(`{"state":"preparing"}`), []byte(`{"state":"closed"}`)
	for name, tc := range map[string]struct {
		seed   func(*testing.T, *store.Store, *ClaudeDriverConfig)
		moved  []domain.ProjectID
		unused bool
	}{
		"nothing left": {unused: true},
		"a cordoned review still running": {
			seed: review(domain.BackendCordonedHostProcess), unused: true,
		},
		"a ward review admitted and not ended": {seed: review("")},
		"an open ward review": {seed: journal(func(t *testing.T, tx *store.InternalTx) error {
			return tx.BeginCodexReviewIntent(t.Context(), "review-left", "preparing", intent)
		})},
		"a closed ward review": {unused: true, seed: journal(func(t *testing.T, tx *store.InternalTx) error {
			if err := tx.BeginCodexReviewIntent(t.Context(), "review-left", "preparing", intent); err != nil {
				return err
			}
			return tx.UpdateCodexReviewIntent(t.Context(), "review-left", "preparing", "closed", intent, closed)
		})},
		"a ward review's workspace": {seed: journal(func(t *testing.T, tx *store.InternalTx) error {
			return tx.RecordCodexReviewWorkspace(t.Context(), "run-1", "volume-left", []byte(`{}`))
		})},
		"reserved container memory": {seed: func(t *testing.T, st *store.Store, _ *ClaudeDriverConfig) {
			memory := engine.DaemonMemory{
				Store: st, Now: time.Now, Bound: runnerio.LaunchBound{BudgetMiB: 16384, RuntimeVersion: runnerio.RuntimeNone},
			}
			if _, err := memory.TryReserve(t.Context(), passWork("pass-left")); err != nil {
				t.Fatal(err)
			}
		}},
		"an interrupted ward proof": {seed: func(t *testing.T, _ *store.Store, cfg *ClaudeDriverConfig) {
			if err := os.MkdirAll(filepath.Join(cfg.StateDir, adapterConformanceDir, "proof-left"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		"an open task verified in a container": {seed: func(t *testing.T, st *store.Store, cfg *ClaudeDriverConfig) {
			writeVerificationRecord(t, cfg.StateDir, string(startedTask(t, st, project)))
		}},
		"a verification record that can't be read": {seed: func(t *testing.T, _ *store.Store, cfg *ClaudeDriverConfig) {
			writeVerificationRecord(t, cfg.StateDir, "")
		}},
		"a shadow reviewer's image": {seed: func(_ *testing.T, _ *store.Store, cfg *ClaudeDriverConfig) {
			cfg.ShadowReviewImage = cfg.ReviewImage
		}},
		"a project not moved": {moved: []domain.ProjectID{"project-tools"}},
		"a reviewer with no pinned CLI": {seed: func(_ *testing.T, _ *store.Store, cfg *ClaudeDriverConfig) {
			cfg.Cordon.CodexCLI, cfg.Cordon.CodexCLISHA256 = "", ""
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			cfg := nativeCodexConfig()
			cfg.StateDir = t.TempDir()
			moved := tc.moved
			if moved == nil {
				moved = []domain.ProjectID{project}
			}
			cfg.Served = []ServedProject{{ProjectID: project, RecipeBinding: &domain.RecipeBinding{}}}
			if tc.seed != nil {
				tc.seed(t, st, &cfg)
			}
			if err := containersUnused(t.Context(), st, movedAuthorities(moved...), cfg, time.Now()); (err == nil) != tc.unused {
				t.Fatalf("containersUnused = %v, want unused %t", err, tc.unused)
			}
		})
	}
}

func startedTask(t *testing.T, st *store.Store, project domain.ProjectID) domain.TaskID {
	t.Helper()
	const runID = domain.RunID("run-started")
	seedCaptureRunIn(t, st, runID, project)
	return startTaskOf(t, st, runID)
}

func startTaskOf(t *testing.T, st *store.Store, runID domain.RunID) domain.TaskID {
	t.Helper()
	var task domain.TaskID
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		task = run.TaskID
		return tx.RecordTaskLifecycleFact(t.Context(), task, domain.TaskLifecycleFact{
			Kind: domain.TaskLifecycleStarted, RunID: runID, SourceID: "start:" + string(runID), RecordedAt: activeResourceTestTime,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return task
}

func writeVerificationRecord(t *testing.T, stateDir, task string) {
	t.Helper()
	dir := filepath.Join(stateDir, taskVerificationDir, "run-key")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "owner.json"), []byte(`{"version":1,"task_id":"`+task+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAWardTaskKeepsContainersOnWhileItCanBeStopped(t *testing.T) {
	t.Parallel()
	abandon := func(t *testing.T, tx *store.WriteTx, task domain.Task) error {
		_, err := tx.AbandonTask(t.Context(), task.ID, activeResourceTestTime.Add(time.Minute))
		return err
	}
	stop := func(t *testing.T, tx *store.WriteTx, task domain.Task) error {
		state, err := tx.ServerState(t.Context())
		if err != nil {
			return err
		}
		_, _, err = tx.StopTask(t.Context(), domain.StopTaskRequest{
			CommandID: "stop-1", DeviceID: "device-1", TaskID: task.ID, ProjectID: task.ProjectID,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: 1,
		}, activeResourceTestTime.Add(2*time.Minute))
		return err
	}
	for name, tc := range map[string]struct {
		unstarted bool
		steps     []func(*testing.T, *store.WriteTx, domain.Task) error
		free      bool
	}{
		"open":                        {},
		"no recorded start":           {unstarted: true},
		"abandoned":                   {steps: []func(*testing.T, *store.WriteTx, domain.Task) error{abandon}, free: true},
		"abandoned, with a stop owed": {steps: []func(*testing.T, *store.WriteTx, domain.Task) error{abandon, stop}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := stopStore(t, true)
			if !tc.unstarted {
				startTaskOf(t, st, "stop-run")
			}
			for _, step := range tc.steps {
				if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
					run, err := tx.GetRun(t.Context(), "stop-run")
					if err != nil {
						return err
					}
					task, err := tx.GetTask(t.Context(), run.TaskID)
					if err != nil {
						return err
					}
					return step(t, tx, task)
				}); err != nil {
					t.Fatal(err)
				}
			}
			err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				return noStopNeedsContainers(t.Context(), tx, t.TempDir())
			})
			if (err == nil) != tc.free {
				t.Fatalf("noStopNeedsContainers = %v, want free %t", err, tc.free)
			}
			if err != nil && !strings.Contains(err.Error(), string(stopTestInvocation)) {
				t.Fatalf("noStopNeedsContainers = %v, want the ward invocation named", err)
			}
		})
	}
}

func TestTheWardBackendComposesWithoutAContainerCLIOnlyWhenContainersAreOff(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st := storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{})
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := signet.NewBlobStore(filepath.Join(root, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := noImageClaudeConfig(ClaudeDriverConfig{
		StateDir: root, SeedRoot: filepath.Join(root, "seed"), ContainerBin: filepath.Join(root, "absent", "container"),
		ExporterImage:     "ghcr.io/x/exporter@sha256:" + strings.Repeat("b", 64),
		ProviderEndpoints: []string{"api.anthropic.com:443"},
	})
	compose := func(cfg ClaudeDriverConfig) (ward.Runtime, ward.Config, *ward.Backend, error) {
		return composeWardBackend(cfg, adapters, adapters.Leaser, blobs, filepath.Join(root, "scratch"), slog.New(slog.DiscardHandler))
	}
	if _, _, _, err := compose(cfg); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a start that needs containers = %v, want %v", err, fs.ErrNotExist)
	}
	cfg.containersOff = true
	runtime, config, backend, err := compose(cfg)
	if err != nil {
		t.Fatalf("a start without containers = %v", err)
	}
	if proved := backend.ProvenImages(); len(proved) != 0 {
		t.Fatalf("a start without containers proved %v", proved)
	}
	lifecycle, err := ward.NewCodexReviewLifecycle(runtime, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	leaser, err := ward.NewRuntimeCodexReviewVolumeLeaser(runtime)
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := ward.NewCodexReviewRecovery(lifecycle, adapters.Journal, leaser, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := recovery.Reconcile(t.Context()); err != nil {
		t.Fatalf("review recovery without containers = %v", err)
	}
}
