package daemoncompose

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestLeftoverWardWorkStopsTheStart(t *testing.T) {
	t.Parallel()
	const project = domain.ProjectID("project-gadgets")
	seedRun := func(t *testing.T, tx *store.WriteTx) error {
		return tx.PutRun(t.Context(), domain.Run{
			ID: "run-1", ProjectID: project, SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		})
	}
	write := func(records func(*testing.T, *store.WriteTx) error) func(*testing.T, string) *store.Store {
		return func(t *testing.T, _ string) *store.Store {
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if err := st.Write(t.Context(), func(tx *store.WriteTx) error { return records(t, tx) }); err != nil {
				t.Fatal(err)
			}
			return st
		}
	}
	review := func(role domain.RoleName, class domain.RunnerBackendClass) func(*testing.T, string) *store.Store {
		return write(func(t *testing.T, tx *store.WriteTx) error {
			admission := fake.ReviewAdmission(role, "run-1", "review-left")
			if class != "" {
				admission.RunnerClass, admission.ExecutionHostID = class, domain.DaemonHostID
			}
			if err := seedRun(t, tx); err != nil {
				return err
			}
			return tx.PutReviewAdmission(t.Context(), admission)
		})
	}
	reserve := func(reservation domain.LaunchReservation) func(*testing.T, string) *store.Store {
		reservation.MemoryMiB = 1024
		return write(func(t *testing.T, tx *store.WriteTx) error {
			if err := seedRun(t, tx); err != nil {
				return err
			}
			return tx.RequireMachineCapacity(t.Context(), 4096, reservation, activeResourceTestTime)
		})
	}
	journal := func(record func(*testing.T, *store.InternalTx) error) func(*testing.T, string) *store.Store {
		return func(t *testing.T, _ string) *store.Store {
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error { return record(t, tx) }); err != nil {
				t.Fatal(err)
			}
			return st
		}
	}
	intent, closed := []byte(`{"state":"preparing"}`), []byte(`{"state":"closed"}`)
	for name, tc := range map[string]struct {
		seed func(*testing.T, string) *store.Store
		left string
	}{
		"nothing left":                    {seed: write(func(*testing.T, *store.WriteTx) error { return nil })},
		"a cordoned review still running": {seed: review(domain.RoleReviewer, domain.BackendCordonedHostProcess)},
		"a cordoned shadow review not ended": {
			left: "shadow review review-left", seed: review(domain.RoleShadowReviewer, domain.BackendCordonedHostProcess),
		},
		"a ward execution not ended": {left: string(stopTestInvocation), seed: func(t *testing.T, _ string) *store.Store {
			return stopStore(t, true)
		}},
		"a ward review not ended": {left: "review-left", seed: review(domain.RoleReviewer, "")},
		"an open ward review intent": {left: "review-left", seed: journal(func(t *testing.T, tx *store.InternalTx) error {
			return tx.BeginCodexReviewIntent(t.Context(), "review-left", "preparing", intent)
		})},
		"a closed ward review intent": {seed: journal(func(t *testing.T, tx *store.InternalTx) error {
			if err := tx.BeginCodexReviewIntent(t.Context(), "review-left", "preparing", intent); err != nil {
				return err
			}
			return tx.UpdateCodexReviewIntent(t.Context(), "review-left", "preparing", "closed", intent, closed)
		})},
		"a ward review's workspace": {left: "run-1", seed: journal(func(t *testing.T, tx *store.InternalTx) error {
			return tx.RecordCodexReviewWorkspace(t.Context(), "run-1", "volume-left", []byte(`{}`))
		})},
		"memory reserved for daemon work": {
			left: "pass-left", seed: reserve(domain.LaunchReservation{InvocationID: "pass-left", Kind: domain.ReservationProofPass}),
		},
		"memory reserved for a verification": {left: "verify-left", seed: reserve(domain.LaunchReservation{
			InvocationID: "verify-left", RunID: "run-1", Kind: domain.ReservationVerification,
		})},
		"an interrupted ward proof": {left: "proof-left", seed: func(t *testing.T, stateDir string) *store.Store {
			if err := os.MkdirAll(filepath.Join(stateDir, adapterConformanceDir, "proof-left"), 0o700); err != nil {
				t.Fatal(err)
			}
			return storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		}},
		"an open task verified in a container": {left: "was verified in a container", seed: func(t *testing.T, stateDir string) *store.Store {
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			writeVerificationRecord(t, stateDir, string(startedTask(t, st, project)), "run-started")
			return st
		}},
		"a verification record that can't be read": {left: "names no task", seed: func(t *testing.T, stateDir string) *store.Store {
			writeVerificationRecord(t, stateDir, "", "run-started")
			return storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			err := requireNoWardWorkLeft(t.Context(), tc.seed(t, stateDir), stateDir, time.Now())
			if tc.left == "" {
				if err != nil {
					t.Fatalf("a start with no ward work left = %v, want it to go on", err)
				}
				return
			}
			var refused *HostCheckError
			if !errors.As(err, &refused) || refused.Check != "ward_work_left" || !strings.Contains(refused.Evidence, tc.left) {
				t.Fatalf("start = %v, want it refused naming %q", err, tc.left)
			}
		})
	}
}

func TestAStopNeverClaimsAContainerVerificationEnded(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if err := refuseStopOfContainerVerification(stateDir, "run-verified"); err != nil {
		t.Fatalf("no records = %v, want nothing to stop", err)
	}
	writeVerificationRecord(t, stateDir, "task-1", "run-verified")
	if err := refuseStopOfContainerVerification(stateDir, "run-other"); err != nil {
		t.Fatalf("another run's record = %v, want nothing to stop", err)
	}
	if err := refuseStopOfContainerVerification(stateDir, "run-verified"); !errors.Is(err, domain.ErrWardRetired) {
		t.Fatalf("a container verification = %v, want ErrWardRetired", err)
	}
}

func TestAStopConfirmsOnlyAnEndedShadowReview(t *testing.T) {
	t.Parallel()
	review := domain.ReviewRequestRecord{InvocationID: "review-routed", RunID: "run-1", Round: 1}
	shadow := string(engine.ProductionShadowReviewInvocationID(review.RunID, review.Round))
	request := func(t *testing.T, tx *store.InternalTx) error {
		return tx.RecordCodexReviewRequest(t.Context(), shadow, []byte(`{"retained":"request"}`))
	}
	outcome := func(t *testing.T, tx *store.InternalTx) error {
		return errors.Join(request(t, tx), tx.RecordCodexReviewOutcome(t.Context(), shadow, []byte(`{"retained":"outcome"}`)))
	}
	for name, tc := range map[string]struct {
		cordoned bool
		journal  func(*testing.T, *store.InternalTx) error
		ended    bool
	}{
		"never admitted":          {ended: true},
		"admitted, not requested": {cordoned: true, ended: true},
		"requested":               {cordoned: true, journal: request},
		"collected, not released": {cordoned: true, journal: outcome},
		"released": {cordoned: true, ended: true, journal: func(t *testing.T, tx *store.InternalTx) error {
			return errors.Join(outcome(t, tx), tx.MarkCodexReviewOutcomeReady(t.Context(), shadow))
		}},
		"an open ward intent": {journal: func(t *testing.T, tx *store.InternalTx) error {
			return errors.Join(request(t, tx),
				tx.BeginCodexReviewIntent(t.Context(), shadow, "preparing", []byte(`{"state":"preparing"}`)))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if tc.cordoned {
				admission := fake.ReviewAdmission(domain.RoleShadowReviewer, review.RunID, domain.InvocationID(shadow))
				admission.RunnerClass, admission.ExecutionHostID = domain.BackendCordonedHostProcess, domain.DaemonHostID
				if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
					return errors.Join(tx.PutRun(t.Context(), domain.Run{
						ID: review.RunID, ProjectID: "project-gadgets", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
					}), tx.PutReviewAdmission(t.Context(), admission))
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.journal != nil {
				if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error { return tc.journal(t, tx) }); err != nil {
					t.Fatal(err)
				}
			}
			routed := noWardedReview{harness: domain.HarnessClientCodexCLI, intents: storedReviewIntents{store: st}}
			if err := engine.StopTaskReviews(t.Context(), st, review, routed, newEndedShadowReviews(st)); (err == nil) != tc.ended {
				t.Fatalf("stop = %v, want confirmed %v", err, tc.ended)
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

func writeVerificationRecord(t *testing.T, stateDir, task, run string) {
	t.Helper()
	dir := filepath.Join(stateDir, taskVerificationDir, "run-key")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "owner.json"), []byte(`{"version":1,"task_id":"`+task+`","run_id":"`+run+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAWardTaskStopsTheStartWhileItCanBeStopped(t *testing.T) {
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
