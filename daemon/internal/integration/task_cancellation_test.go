package integration_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestTaskCancellationStopsDurableFakeRuntimeAcrossRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "restarted-driver"}[restart], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
				driveApprovedCampaign(t, f)
				invocation := productionInvocationForRun(attemptSweepRunID)
				f.driver.Script(invocation, fake.StageScript{RunningInspects: 100, Outcome: fake.OutcomeComplete, Result: exec.StageResult{Summary: "late output"}})
				for range 3 {
					if _, err := f.engine.Reconcile(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				live, err := f.driver.Inspect(t.Context(), invocation)
				if err != nil || !live.Live {
					t.Fatalf("expected live fixture: %+v, %v", live, err)
				}
				var run domain.Run
				if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
					var err error
					run, err = tx.GetRun(t.Context(), attemptSweepRunID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				state, err := f.store.ServerState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				command := signet.ClientCommand{
					CommandID: "runtime-stop", DeviceID: deviceA, Kind: domain.CommandKindStopTask, ExpectedEntityVersion: state.Revision,
					StopTask: signet.StopTaskPayload{TaskID: run.TaskID, ProjectID: run.ProjectID, ExpectedSyncEpoch: state.SyncEpoch},
				}
				receipt, err := f.signet.Submit(t.Context(), command)
				if err != nil {
					t.Fatal(err)
				}
				driver := f.driver
				if restart {
					driver, err = fake.NewStageDriverAt(filepath.Join(f.root, "driver"))
					if err != nil {
						t.Fatal(err)
					}
				}
				coordinator, err := engine.New(f.store, f.signet, driver, engine.WithTaskCancellationRuntime(engine.TaskCancellationRuntime{
					Timeout: time.Second,
					StopRun: func(ctx context.Context, owned domain.Run, reviews []domain.ReviewRequestRecord) ([]string, error) {
						if len(reviews) != 0 {
							return nil, errors.New("fixture unexpectedly owns review work")
						}
						for _, stage := range owned.Stages {
							for _, attempt := range stage.Attempts {
								if err := driver.Cancel(ctx, attempt.InvocationID); err != nil {
									return nil, err
								}
								result, err := driver.Collect(ctx, attempt.InvocationID)
								if err != nil {
									return nil, err
								}
								if result.Status != exec.StatusCanceled && result.Status != exec.StatusCompleted {
									return nil, errors.New("fake runtime did not settle")
								}
							}
						}
						return nil, nil
					},
				}))
				if err != nil {
					t.Fatal(err)
				}
				if err := coordinator.ReconcileTaskCancellations(t.Context()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if err := coordinator.ReconcileTaskCancellations(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
					task, err := tx.GetTask(t.Context(), run.TaskID)
					want := domain.TaskCancellationConfirmed
					if restart {
						want = domain.TaskCancellationFailed
					}
					if err == nil && (task.Cancellation.State != want || domain.TaskWIP(task) != restart) {
						t.Fatalf("stopped task retained WIP or lacks confirmation: %+v", task)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				settled, err := driver.Collect(t.Context(), invocation)
				if restart {
					if !errors.Is(err, exec.ErrNoResult) {
						t.Fatalf("lost session invented a result: %+v, %v", settled, err)
					}
				} else if err != nil || settled.Status != exec.StatusCanceled {
					t.Fatalf("owned invocation: %+v, %v", settled, err)
				}
				replayed, err := f.signet.Submit(t.Context(), command)
				if err != nil || !reflect.DeepEqual(receipt, replayed) {
					t.Fatal("Stop receipt changed after confirmation")
				}
				before, _ := f.store.ServerState(t.Context())
				if err := coordinator.ReconcileTaskCancellations(t.Context()); err != nil {
					t.Fatal(err)
				}
				after, _ := f.store.ServerState(t.Context())
				if before != after {
					t.Fatal("repeated runtime proof changed revision")
				}
			})
		})
	}
}

func TestTaskStopRetiresItsSpecificationFailureCard(t *testing.T) {
	for _, collectFirst := range []bool{true, false} {
		name := map[bool]string{true: "collected-before-confirmation", false: "confirmed-before-collection"}[collectFirst]
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
				_, specificationRunID := submitCampaignSpecification(t, f)
				invocation := domain.InvocationID(engine.SpecificationDispatchMarkerKey(specificationRunID))
				f.driver.Script(invocation, fake.StageScript{
					RunningInspects: 100, Outcome: fake.OutcomeComplete,
					Result: exec.StageResult{Artifacts: []domain.Digest{}, Summary: "late specification"},
				})
				if started := reconcileCapabilityRetryPass(t, f, "specification start"); started.InvocationsStarted != 1 {
					t.Fatalf("first pass = %+v, want the specification started", started)
				}
				if live, err := f.driver.Inspect(t.Context(), invocation); err != nil || !live.Live {
					t.Fatalf("expected a live specification: %+v, %v", live, err)
				}
				var run domain.Run
				if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
					var err error
					run, err = tx.GetRun(t.Context(), specificationRunID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				state, err := f.store.ServerState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
					CommandID: "specification-stop", DeviceID: deviceA, Kind: domain.CommandKindStopTask,
					ExpectedEntityVersion: state.Revision,
					StopTask:              signet.StopTaskPayload{TaskID: run.TaskID, ProjectID: run.ProjectID, ExpectedSyncEpoch: state.SyncEpoch},
				}); err != nil {
					t.Fatal(err)
				}
				coordinator, err := engine.New(f.store, f.signet, f.driver, engine.WithTaskCancellationRuntime(engine.TaskCancellationRuntime{
					Timeout: time.Second,
					StopRun: func(ctx context.Context, owned domain.Run, _ []domain.ReviewRequestRecord) ([]string, error) {
						if owned.ID != specificationRunID {
							return nil, nil
						}
						return nil, f.driver.Cancel(ctx, invocation)
					},
				}))
				if err != nil {
					t.Fatal(err)
				}
				confirm := func() {
					t.Helper()
					for range 2 {
						if err := coordinator.ReconcileTaskCancellations(t.Context()); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
					}
				}
				cardID := domain.ItemID("execution-failure-" + string(invocation))
				if collectFirst {
					if err := f.driver.Cancel(t.Context(), invocation); err != nil {
						t.Fatal(err)
					}
					reconcileCapabilityRetryPass(t, f, "collect canceled specification")
					card, err := f.signet.GetAttentionItem(t.Context(), cardID)
					if err != nil || card.Item.Status != domain.StatusOpen {
						t.Fatalf("canceled specification card before confirmation: %+v, %v", card.Item.Status, err)
					}
					confirm()
					if card, err := f.signet.GetAttentionItem(t.Context(), cardID); err != nil || card.Item.Status != domain.StatusExpired {
						t.Fatalf("card after confirmation = %+v, %v; want expired", card.Item.Status, err)
					}
				} else {
					confirm()
					if _, err := f.signet.GetAttentionItem(t.Context(), cardID); !errors.Is(err, store.ErrNotFound) {
						t.Fatalf("card raised before collection: %v", err)
					}
					reconcileCapabilityRetryPass(t, f, "collect after confirmation")
					if card, err := f.signet.GetAttentionItem(t.Context(), cardID); err != nil || card.Item.Status != domain.StatusExpired {
						t.Fatalf("card after the collecting pass = %+v, %v; want expired", card.Item.Status, err)
					}
				}
				for pass := range 3 {
					if result := reconcileCapabilityRetryPass(t, f, "after stop"); result.InvocationsStarted != 0 {
						t.Fatalf("pass %d after Stop started work: %+v", pass, result)
					}
				}
				if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
					task, err := tx.GetTask(t.Context(), run.TaskID)
					if err != nil {
						return err
					}
					if task.Cancellation == nil || task.Cancellation.State != domain.TaskCancellationConfirmed || domain.TaskWIP(task) {
						t.Fatalf("stopped task lost its fence or kept WIP: %+v", task.Cancellation)
					}
					item, err := tx.GetAttentionItem(t.Context(), cardID)
					if err != nil {
						return err
					}
					if item.Status != domain.StatusExpired || item.Conclusion == nil ||
						item.Conclusion.Cause != domain.ConcludedByExpiry {
						t.Fatalf("card after confirmed Stop = %s, conclusion %+v", item.Status, item.Conclusion)
					}
					open, err := tx.ListOpenAttentionItemRecordsForTask(t.Context(), run.TaskID)
					if err != nil {
						return err
					}
					for _, other := range open {
						if other.Type == domain.AttentionExecutionFailure {
							t.Fatalf("stopped task still has an open execution failure: %s", other.ID)
						}
					}
					if _, err := tx.GetInbox(t.Context(), string(invocation)); err != nil {
						return fmt.Errorf("specification terminal: %w", err)
					}
					outcome, err := tx.GetExecutionOutcomeRecord(t.Context(), invocation)
					if err != nil || outcome.Status != domain.ExecutionOutcomeCanceled {
						t.Fatalf("execution outcome = %+v, %v; want canceled history", outcome, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestConfirmedStopRetiresAHeldNeverLaunchedRemediation(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	p.scriptCleanReview(2, p.baseSHA, p.replay.HeadSHA)
	scriptAdjudication(t, driver, remediateVerdict(findings[0].ID))
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}

	remediationID := domain.InvocationID(fmt.Sprintf("inv-remediate-2-%s", p.runID))
	var checks, proofs atomic.Int32
	p.restartDurableState(t)
	lock, err := daemonlock.Acquire(p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	p.workflow = p.newEngineForMode(
		t, productionCrashSeams{}, true, map[domain.Digest]bool{p.recipeD: true}, domain.ModeUnattended, false,
		engine.WithDaemonLock(lock),
		engine.WithStartAuthorityCheck(func(_ context.Context, id domain.InvocationID, _ exec.StartSpec) error {
			if id == remediationID {
				checks.Add(1)
				return fmt.Errorf("pre-job probe: %w", exec.ErrPreJobRefused)
			}
			return nil
		}),
		engine.WithTaskCancellationRuntime(engine.TaskCancellationRuntime{
			Timeout: time.Minute,
			StopRun: func(ctx context.Context, run domain.Run, reviews []domain.ReviewRequestRecord) ([]string, error) {
				for _, stage := range run.Stages {
					for _, attempt := range stage.Attempts {
						err := p.driver.Cancel(ctx, attempt.InvocationID)
						if attempt.InvocationID == remediationID {
							if !errors.Is(err, exec.ErrUnknownInvocation) {
								return nil, fmt.Errorf("the held remediation launched: %w", err)
							}
							proofs.Add(1)
							continue
						}
						if err != nil {
							return nil, err
						}
						if _, err := p.driver.Collect(ctx, attempt.InvocationID); err != nil {
							return nil, err
						}
					}
				}
				for _, review := range reviews {
					if _, err := p.reviewer.Poll(ctx, review.InvocationID); err != nil {
						return nil, err
					}
				}
				return nil, nil
			},
		}),
	)
	var (
		run   domain.Run
		entry store.QueueEntry
		holds []domain.RunHoldSpan
		task  domain.Task
	)
	until := func(what string, pass func(context.Context) error, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
			if err := pass(p.ctx); err != nil {
				t.Fatal(err)
			}
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				var err error
				if run, err = tx.GetRun(p.ctx, p.runID); err != nil {
					return err
				}
				if task, err = tx.GetTask(p.ctx, run.TaskID); err != nil {
					return err
				}
				if entry, err = tx.GetOutbox(p.ctx, string(remediationID)); err != nil {
					return err
				}
				holds, err = tx.ListRunHoldSpans(p.ctx, p.runID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if done() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no pass reached: %s (holds %+v, cancellation %+v)", what, holds, task.Cancellation)
			}
		}
	}
	reconcile := func(ctx context.Context) error {
		_, err := p.workflow.Reconcile(ctx)
		return err
	}
	until("the held remediation", reconcile, func() bool {
		return slices.ContainsFunc(holds, func(hold domain.RunHoldSpan) bool {
			return hold.Reason == domain.HoldAdmissionPolicyRefused && hold.InvocationID != nil && *hold.InvocationID == remediationID
		})
	})
	recorded := slices.ContainsFunc(run.Stages, func(stage domain.Stage) bool {
		return slices.ContainsFunc(stage.Attempts, func(attempt domain.Attempt) bool {
			return attempt.InvocationID == remediationID
		})
	})
	if !recorded || entry.Dispatched() {
		t.Fatalf("held remediation: attempt recorded %t, intent dispatched %t; want only the attempt", recorded, entry.Dispatched())
	}

	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(p.ctx, domain.Device{ID: "client-device", DisplayName: "Client", Status: domain.DeviceActive, PairedAt: p.now, Scope: domain.DeviceScopeOperator})
	}); err != nil {
		t.Fatal(err)
	}
	state, err := p.store.ServerState(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.attention.Submit(p.ctx, signet.ClientCommand{
		CommandID: "stop-held-remediation", DeviceID: "client-device", Kind: domain.CommandKindStopTask,
		ExpectedEntityVersion: state.Revision,
		StopTask:              signet.StopTaskPayload{TaskID: run.TaskID, ProjectID: p.projectID, ExpectedSyncEpoch: state.SyncEpoch},
	}); err != nil {
		t.Fatal(err)
	}
	requested := true
	until("a pass under the requested Stop", reconcile, func() bool {
		requested = task.Cancellation != nil && task.Cancellation.State == domain.TaskCancellationRequested
		return true
	})
	if !requested || entry.Dispatched() {
		t.Fatalf("pass under the Stop: requested %t, intent dispatched %t; want only the request", requested, entry.Dispatched())
	}
	until("the confirmed Stop", p.workflow.ReconcileTaskCancellations, func() bool {
		return task.Cancellation != nil && task.Cancellation.State != domain.TaskCancellationRequested
	})
	if task.Cancellation.State != domain.TaskCancellationConfirmed || proofs.Load() == 0 {
		t.Fatalf("Stop ended %s after %d proofs, want it confirmed by one", task.Cancellation.State, proofs.Load())
	}
	until("the retired intent", reconcile, func() bool { return entry.Dispatched() })
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		outcome, err := tx.GetExecutionOutcomeRecord(p.ctx, remediationID)
		if err != nil {
			return err
		}
		if outcome.Status != domain.ExecutionOutcomeCanceled {
			t.Errorf("never-launched remediation ended %s, want canceled", outcome.Status)
		}
		readiness, err := tx.RestartReadiness(p.ctx, time.Now().UTC(), nil)
		if err == nil && slices.ContainsFunc(readiness.Blockers, func(b domain.RestartBlocker) bool {
			return b.Kind == domain.RestartBlockerExecutionLaunch
		}) {
			t.Errorf("a never-launched remediation still holds its slot: %+v", readiness.Blockers)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checked, recordedHolds := checks.Load(), len(holds)
	for range 3 {
		if err := reconcile(p.ctx); err != nil {
			t.Fatal(err)
		}
	}
	until("the last hold read", func(context.Context) error { return nil }, func() bool { return true })
	if checks.Load() != checked || len(holds) != recordedHolds {
		t.Fatalf("passes after the confirmed Stop checked the start %d more times and took its holds from %d to %+v, want no change",
			checks.Load()-checked, recordedHolds, holds)
	}
	if _, err := p.driver.Inspect(p.ctx, remediationID); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("the retired remediation reached the driver: %v", err)
	}
}

func TestConfirmedStopExpiresAnEarlierFailureCardItsSavedDecisionCantRevive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
		_, specificationRunID := submitCampaignSpecification(t, f)
		invocation := domain.InvocationID(engine.SpecificationDispatchMarkerKey(specificationRunID))
		f.driver.Script(invocation, fake.StageScript{Outcome: fake.OutcomeFail, Result: exec.StageResult{Artifacts: []domain.Digest{}, Summary: "The specification failed."}})
		reconcileCapabilityRetryPass(t, f, "specification start")
		reconcileCapabilityRetryPass(t, f, "collect lost specification")
		card, err := f.signet.GetAttentionItem(t.Context(), domain.ItemID("execution-failure-"+string(invocation)))
		if err != nil {
			t.Fatal(err)
		}
		if card.Item.Status != domain.StatusOpen || !card.Item.Offers(domain.ActionDiscuss) {
			t.Fatalf("failure card before Stop = %s offering %v, want an open discussion", card.Item.Status, card.Item.RequestedDecision)
		}
		saved := signet.ClientCommand{
			CommandID: "discuss-after-stop", DeviceID: deviceA, ExpectedEntityVersion: card.EntityVersion,
			Payload: signet.DecisionPayload{
				ItemID: card.Item.ID, Action: domain.ActionDiscuss, ItemVersion: card.Item.ItemVersion, Message: "Why did it fail?",
			},
		}
		var run domain.Run
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			run, err = tx.GetRun(t.Context(), *card.Item.Subject.RunID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		state, err := f.store.ServerState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
			CommandID: "failure-stop", DeviceID: deviceA, Kind: domain.CommandKindStopTask,
			ExpectedEntityVersion: state.Revision,
			StopTask:              signet.StopTaskPayload{TaskID: run.TaskID, ProjectID: run.ProjectID, ExpectedSyncEpoch: state.SyncEpoch},
		}); err != nil {
			t.Fatal(err)
		}
		coordinator, err := engine.New(f.store, f.signet, f.driver, engine.WithTaskCancellationRuntime(engine.TaskCancellationRuntime{
			Timeout: time.Second,
			StopRun: func(context.Context, domain.Run, []domain.ReviewRequestRecord) ([]string, error) { return nil, nil },
		}))
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := coordinator.ReconcileTaskCancellations(t.Context()); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}

		expired, err := f.signet.GetAttentionItem(t.Context(), card.Item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if expired.Item.Status != domain.StatusExpired || expired.Item.Conclusion == nil ||
			expired.Item.Conclusion.Cause != domain.ConcludedByExpiry || expired.Item.Conclusion.Reason != "This task was stopped." ||
			expired.Item.DecidedAt != nil || expired.Item.ItemVersion != card.Item.ItemVersion+1 ||
			!reflect.DeepEqual(expired.Item.ExecutionFailure, card.Item.ExecutionFailure) {
			t.Fatalf("failure card after confirmed Stop = %+v, want the same facts expired once by the Stop", expired.Item)
		}
		var closed *signet.ClosedItemError
		if _, err := f.signet.Submit(t.Context(), saved); !errors.As(err, &closed) || closed.Item.Status != domain.StatusExpired {
			t.Fatalf("saved decision after confirmed Stop = %v, want the expired card as its replacement", err)
		}
		settled, err := f.store.ServerState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for pass := range 3 {
			if result := reconcileCapabilityRetryPass(t, f, "after stop"); result.InvocationsStarted != 0 {
				t.Fatalf("pass %d after Stop started work: %+v", pass, result)
			}
		}
		if again, err := f.store.ServerState(t.Context()); err != nil || again.Revision != settled.Revision {
			t.Fatalf("passes after Stop moved revision %d -> %+v, %v", settled.Revision, again, err)
		}
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			task, err := tx.GetTask(t.Context(), run.TaskID)
			if err != nil {
				return err
			}
			if lifecycle := task.DisplayLifecycle(nil); lifecycle == nil || *lifecycle != domain.TaskStopped {
				t.Fatalf("task lifecycle after Stop = %v, want stopped", lifecycle)
			}
			open, err := tx.ListOpenAttentionItemRecordsForTask(t.Context(), run.TaskID)
			if err != nil {
				return err
			}
			if len(open) != 0 {
				t.Fatalf("stopped task still has open cards: %+v", open)
			}
			if _, err := tx.GetCommand(t.Context(), saved.CommandID); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("refused decision recorded a command: %v", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if latest, err := f.signet.GetAttentionItem(t.Context(), card.Item.ID); err != nil || !reflect.DeepEqual(latest, expired) {
			t.Fatalf("expired card changed after the Stop: %+v, %v", latest, err)
		}
	})
}
