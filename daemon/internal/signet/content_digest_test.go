package signet_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func requireValidDigest(t *testing.T, label string, digest *domain.Digest) domain.Digest {
	t.Helper()
	if digest == nil {
		t.Fatalf("%s content_digest is nil", label)
	}
	if !contentaddr.Valid(string(*digest)) {
		t.Fatalf("%s content_digest = %q, want valid sha256 digest", label, *digest)
	}
	return *digest
}

func runSnapshotByID(t *testing.T, runs []signet.RunSnapshot, id domain.RunID) signet.RunSnapshot {
	t.Helper()
	for _, r := range runs {
		if r.Run.ID == id {
			return r
		}
	}
	t.Fatalf("run %s not found in %d snapshots", id, len(runs))
	return signet.RunSnapshot{}
}

func taskSnapshotByID(t *testing.T, tasks []signet.TaskSnapshot, id domain.TaskID) signet.TaskSnapshot {
	t.Helper()
	for _, task := range tasks {
		if task.Task.ID == id {
			return task
		}
	}
	t.Fatalf("task %s not found in %d snapshots", id, len(tasks))
	return signet.TaskSnapshot{}
}

func seedDigestEntity(
	t *testing.T, f corpusFixture, issueNumber int, runID domain.RunID, invID domain.InvocationID,
) (domain.TaskID, domain.ExecutionAdmission) {
	t.Helper()
	ctx := t.Context()
	var taskID domain.TaskID
	f.mustWrite(t, func(tx *store.WriteTx) error {
		task, err := tx.GetOrCreateTask(ctx, "proj-1", domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: corpusRepositoryID, IssueNumber: issueNumber},
		})
		if err != nil {
			return err
		}
		taskID = task.ID
		run := corpusRun(runID, corpusAttempt(runID, invID))
		run.TaskID = taskID
		run.SpecDigest = testDigest("f")
		run.PolicyDigest = testDigest("9")
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		_, _, err = tx.EnqueueOutbox(ctx, string(invID), string(domain.ProductionInvocationRequestedKind),
			productionIntentPayload(invID, runID, corpusStageID(runID)))
		return err
	})
	input := corpusAdmissionInput(runID, corpusStageID(runID), corpusAttempt(runID, invID).ID, invID, f.at)
	input.SpecDigest = testDigest("f")
	input.PolicyDigest = testDigest("9")
	admission, err := domain.NewExecutionAdmission(input)
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	})
	f.mustWriteInternal(t, func(tx *store.InternalTx) error {
		return tx.MarkOutboxDispatched(ctx, string(invID))
	})
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestoneRunSubmitted, InvocationID: &invID, RecordedAt: f.at,
	})
	f.observe(t, domain.InvocationObservation{
		InvocationID: invID, RunID: runID, Status: domain.ObservedStatusRunning, Live: true, ObservedAt: f.at,
	})
	return taskID, admission
}

func TestContentDigestIgnoresUnrelatedWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newCorpusFixture(t)
	f.seedAuthIdentity(t)
	taskA, admA := seedDigestEntity(t, f, 101, "run-a", "inv-a")
	f.seedExport(t, admA)
	taskB, admB := seedDigestEntity(t, f, 102, "run-b", "inv-b")
	f.seedExport(t, admB)

	firstBoot, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap 1: %v", err)
	}
	secondBoot, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap 2: %v", err)
	}
	firstRuns, err := f.service.ListRuns(ctx)
	if err != nil {
		t.Fatalf("ListRuns 1: %v", err)
	}

	wantRuns := map[domain.RunID]domain.Digest{
		"run-a": requireValidDigest(t, "run-a", runSnapshotByID(t, firstBoot.Runs, "run-a").ContentDigest),
		"run-b": requireValidDigest(t, "run-b", runSnapshotByID(t, firstBoot.Runs, "run-b").ContentDigest),
	}
	wantTasks := map[domain.TaskID]domain.Digest{
		taskA: requireValidDigest(t, "task-a", taskSnapshotByID(t, firstBoot.Tasks, taskA).ContentDigest),
		taskB: requireValidDigest(t, "task-b", taskSnapshotByID(t, firstBoot.Tasks, taskB).ContentDigest),
	}
	for id, want := range wantRuns {
		if got := requireValidDigest(t, string(id)+" repeat", runSnapshotByID(t, secondBoot.Runs, id).ContentDigest); got != want {
			t.Fatalf("repeat Bootstrap run %s digest = %s, want %s", id, got, want)
		}
		if got := requireValidDigest(t, string(id)+" list", runSnapshotByID(t, firstRuns, id).ContentDigest); got != want {
			t.Fatalf("ListRuns run %s digest = %s, want %s", id, got, want)
		}
	}
	for id, want := range wantTasks {
		if got := requireValidDigest(t, string(id)+" repeat", taskSnapshotByID(t, secondBoot.Tasks, id).ContentDigest); got != want {
			t.Fatalf("repeat Bootstrap task %s digest = %s, want %s", id, got, want)
		}
	}

	_, _ = seedDigestEntity(t, f, 103, "run-unrelated", "inv-unrelated")
	unrelatedRun := domain.RunID("run-unrelated")
	f.seedItem(t, domain.AttentionItem{
		ID: "item-unrelated", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(unrelatedRun), RunID: &unrelatedRun},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason: "unrelated item", RequestedDecision: []domain.Action{domain.ActionApprove},
		DecisionSurface:   domain.DecisionSurfaceRef{Epoch: 1, Digest: domain.Digest("sha256:" + strings.Repeat("1", 64))},
		PRHeadSHA:         strings.Repeat("2", 40),
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		Status:            domain.StatusOpen,
	})

	afterBoot, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap after unrelated writes: %v", err)
	}
	if afterBoot.Revision <= firstBoot.Revision {
		t.Fatalf("server revision = %d, want > %d", afterBoot.Revision, firstBoot.Revision)
	}
	afterRuns, err := f.service.ListRuns(ctx)
	if err != nil {
		t.Fatalf("ListRuns after unrelated writes: %v", err)
	}
	for id, want := range wantRuns {
		bootRun := runSnapshotByID(t, afterBoot.Runs, id)
		if bootRun.AsOfRevision != afterBoot.Revision {
			t.Errorf("run %s as_of_revision = %d, want %d", id, bootRun.AsOfRevision, afterBoot.Revision)
		}
		if got := requireValidDigest(t, string(id)+" after boot", bootRun.ContentDigest); got != want {
			t.Errorf("Bootstrap run %s digest changed after unrelated write: %s -> %s", id, want, got)
		}
		listRun := runSnapshotByID(t, afterRuns, id)
		if got := requireValidDigest(t, string(id)+" after list", listRun.ContentDigest); got != want {
			t.Errorf("ListRuns run %s digest changed after unrelated write: %s -> %s", id, want, got)
		}
	}
	for id, want := range wantTasks {
		bootTask := taskSnapshotByID(t, afterBoot.Tasks, id)
		if bootTask.AsOfRevision != afterBoot.Revision {
			t.Errorf("task %s as_of_revision = %d, want %d", id, bootTask.AsOfRevision, afterBoot.Revision)
		}
		if got := requireValidDigest(t, string(id)+" after boot", bootTask.ContentDigest); got != want {
			t.Errorf("Bootstrap task %s digest changed after unrelated write: %s -> %s", id, want, got)
		}
	}
}

func TestContentDigestChangesOnEntityMutations(t *testing.T) {
	t.Parallel()
	type mutationCase struct {
		name               string
		entity             string
		taskMustStayStable bool
		mutate             func(t *testing.T, f corpusFixture, taskID domain.TaskID, runID domain.RunID, invID domain.InvocationID)
	}
	cases := []mutationCase{
		{
			name:   "run milestone",
			entity: "run",
			mutate: func(t *testing.T, f corpusFixture, _ domain.TaskID, runID domain.RunID, invID domain.InvocationID) {
				f.appendMilestone(t, domain.RunMilestone{
					RunID: runID, Kind: domain.MilestoneInvocationStarted, InvocationID: &invID, RecordedAt: f.at.Add(time.Minute),
				})
			},
		},
		{
			name:   "run hold",
			entity: "run",
			mutate: func(t *testing.T, f corpusFixture, _ domain.TaskID, runID domain.RunID, invID domain.InvocationID) {
				f.mustWrite(t, func(tx *store.WriteTx) error {
					return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
						RunID: runID, InvocationID: &invID, Reason: domain.HoldScopeConflict,
						FirstObservedAt: f.at.Add(time.Minute), LastObservedAt: f.at.Add(time.Minute),
					})
				})
			},
		},
		{
			name:   "run review round",
			entity: "run",
			mutate: func(t *testing.T, f corpusFixture, _ domain.TaskID, runID domain.RunID, _ domain.InvocationID) {
				f.mustWrite(t, func(tx *store.WriteTx) error {
					return tx.PutReviewRequest(t.Context(), domain.ReviewRequestRecord{
						InvocationID: domain.InvocationID("review-" + string(runID) + "-1"),
						RunID:        runID, Round: 1, BaseSHA: corpusBaseSHA, HeadSHA: "cafebabe",
						RequestedAt: f.at.Add(time.Minute),
					})
				})
			},
		},
		{
			name:               "run billable cost",
			entity:             "run",
			taskMustStayStable: true,
			mutate: func(t *testing.T, f corpusFixture, _ domain.TaskID, runID domain.RunID, _ domain.InvocationID) {
				reviewInv := domain.InvocationID("review-cost-" + string(runID))
				f.mustWrite(t, func(tx *store.WriteTx) error {
					inserted, err := tx.AppendUsageObservations(t.Context(), reviewInv, []exec.UsageMeasurement{{
						Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementBillableCost,
						Metric: "api_cost", Unit: "usd_micros", Quantity: 1250000, Sequence: 1,
						ObservedAt: f.at.Add(time.Minute),
					}})
					if err == nil && inserted != 1 {
						t.Fatalf("AppendUsageObservations inserted = %d, want 1", inserted)
					}
					return err
				})
			},
		},
		{
			name:   "run completion",
			entity: "run",
			mutate: func(t *testing.T, f corpusFixture, _ domain.TaskID, runID domain.RunID, _ domain.InvocationID) {
				f.appendWorkUnitCompleted(t, runID, f.at.Add(4*time.Hour))
			},
		},
		{
			name:   "task display name",
			entity: "task",
			mutate: func(t *testing.T, f corpusFixture, taskID domain.TaskID, _ domain.RunID, _ domain.InvocationID) {
				f.mustWrite(t, func(tx *store.WriteTx) error {
					return tx.SetTaskName(t.Context(), taskID, domain.DisplayName{
						Text: "Renamed task", Source: domain.DisplayNameSourceIssue,
					})
				})
			},
		},
		{
			name:   "task line",
			entity: "task",
			mutate: func(t *testing.T, f corpusFixture, taskID domain.TaskID, _ domain.RunID, _ domain.InvocationID) {
				f.mustWrite(t, func(tx *store.WriteTx) error {
					_, err := tx.AppendTaskLine(t.Context(), domain.TaskLineInput{
						TaskID: taskID, Role: domain.RoleImplementer, Agent: "claude-primary",
						Source: domain.TaskLineSourceSubmitTask, SetBy: "device-1",
					}, f.at.Add(time.Minute))
					return err
				})
			},
		},
		{
			name:   "task attachment",
			entity: "task",
			mutate: func(t *testing.T, f corpusFixture, taskID domain.TaskID, _ domain.RunID, _ domain.InvocationID) {
				f.mustWrite(t, func(tx *store.WriteTx) error {
					return tx.PutTaskAttachments(t.Context(), taskID, []domain.TaskAttachment{{
						Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)), Name: "spec.txt",
						MediaType: domain.TaskAttachmentMediaOctetStream, ClaimedMediaType: "text/plain", SizeBytes: 42,
					}})
				})
			},
		},
		{
			name:   "task cancellation",
			entity: "task",
			mutate: func(t *testing.T, f corpusFixture, taskID domain.TaskID, _ domain.RunID, _ domain.InvocationID) {
				state, err := f.store.ServerState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				f.mustWrite(t, func(tx *store.WriteTx) error {
					_, _, err := tx.StopTask(t.Context(), domain.StopTaskRequest{
						CommandID: "stop-cmd-1", DeviceID: "device-1", TaskID: taskID, ProjectID: "proj-1",
						ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
					}, f.at.Add(time.Minute))
					return err
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newCorpusFixture(t)
			f.seedAuthIdentity(t)
			runID := domain.RunID("run-mut")
			invID := domain.InvocationID("inv-mut")
			var taskID domain.TaskID
			if tc.name == "run completion" {
				policy := f.seedPublishedRun(t, runID, invID)
				f.seedCompletionRecords(t, runID, policy)
				f.appendPublicationReady(t, runID)
				if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
					run, err := tx.GetRun(ctx, runID)
					taskID = run.TaskID
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				taskID, _ = seedDigestEntity(t, f, 201, runID, invID)
				if tc.name == "run billable cost" {
					reviewInv := domain.InvocationID("review-cost-" + string(runID))
					f.mustWrite(t, func(tx *store.WriteTx) error {
						return tx.PutReviewAdmission(ctx, *fake.SeededReviewAdmission(runID, reviewInv))
					})
				}
			}

			before, err := f.service.Bootstrap(ctx)
			if err != nil {
				t.Fatalf("Bootstrap before: %v", err)
			}
			beforeRun := requireValidDigest(t, "before run", runSnapshotByID(t, before.Runs, runID).ContentDigest)
			beforeTask := requireValidDigest(t, "before task", taskSnapshotByID(t, before.Tasks, taskID).ContentDigest)

			tc.mutate(t, f, taskID, runID, invID)

			after, err := f.service.Bootstrap(ctx)
			if err != nil {
				t.Fatalf("Bootstrap after: %v", err)
			}
			afterRun := requireValidDigest(t, "after run", runSnapshotByID(t, after.Runs, runID).ContentDigest)
			afterTask := requireValidDigest(t, "after task", taskSnapshotByID(t, after.Tasks, taskID).ContentDigest)

			if tc.entity == "run" && afterRun == beforeRun {
				t.Errorf("%s: run content_digest unchanged (%s)", tc.name, afterRun)
			}
			if tc.entity == "task" && afterTask == beforeTask {
				t.Errorf("%s: task content_digest unchanged (%s)", tc.name, afterTask)
			}
			if tc.taskMustStayStable && afterTask != beforeTask {
				t.Errorf("%s: task content_digest changed (%s -> %s), want unchanged", tc.name, beforeTask, afterTask)
			}
		})
	}
}

func TestContentDigestStableAcrossClocksAndProducers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 8, 12, 13, 0, 0, 0, time.UTC)
	f := newCorpusFixture(t, signet.WithClock(func() time.Time { return now }))
	f.seedAuthIdentity(t)
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-1", DisplayName: "Test Mac", Status: domain.DeviceActive,
			PairedAt: f.at, Scope: domain.DeviceScopeOperator,
		})
	})

	f.seedTerminalRun(t, "run-finished", "inv-finished", domain.ObservedStatusCompleted, domain.ObservedStatusCompleted)
	runningTaskID, _ := seedDigestEntity(t, f, 301, "run-running", "inv-running")
	f.appendMilestone(t, domain.RunMilestone{
		RunID: "run-running", Kind: domain.MilestoneInvocationStarted,
		InvocationID: ptr(domain.InvocationID("inv-running")), RecordedAt: f.at.Add(time.Minute),
	})
	finding := domain.Finding{
		ID: "finding-stable-1", RunID: "run-running", Source: "codex_local",
		Location: &domain.FindingLocation{Path: "daemon/a.go", StartLine: 1, EndLine: 1},
		Message:  "stable finding", RawText: "stable finding", CreatedAt: f.at.Add(2 * time.Minute),
	}
	review, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-running-1", RunID: "run-running", Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, "run-running", "review-running-1"),
		ConfigurationDigest: testDigest("c"), InstructionDigest: testDigest("d"),
		BaseSHA: corpusBaseSHA, HeadSHA: "cafebabe", CompletedAt: f.at.Add(3 * time.Minute),
		CompletionEvidence: testDigest("e"),
		Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := domain.NewModelAdjudicationEntry(
		finding.ID, domain.GoalAdjacent, nil, domain.RouteDefer, domain.ConfidenceHigh,
		"adjacent", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	adjudication, err := domain.NewFindingAdjudication(
		"run-running", 1, testDigest("f"), review.InstructionDigest, testDigest("9"),
		[]domain.FindingAdjudicationEntry{entry}, "", f.at.Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.PutReviewRequest(ctx, domain.ReviewRequestRecord{
			InvocationID: "review-running-1", RunID: "run-running", Round: 1,
			BaseSHA: corpusBaseSHA, HeadSHA: "cafebabe", RequestedAt: f.at.Add(2 * time.Minute),
		}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, review, []domain.Finding{finding}); err != nil {
			return err
		}
		if err := tx.PutFindingAdjudication(ctx, adjudication); err != nil {
			return err
		}
		if err := tx.PutFindingDisposition(ctx, domain.ReviewDispositionRecord{
			FindingID: finding.ID, RunID: "run-running", Round: 1,
			Disposition: domain.ReviewDispositionDeferred, Reason: "deferred",
			AdjudicationDigest: adjudication.Digest, CreatedAt: f.at.Add(5 * time.Minute),
		}); err != nil {
			return err
		}
		if err := tx.PutReviewRequest(ctx, domain.ReviewRequestRecord{
			InvocationID: "review-finished-1", RunID: "run-finished", Round: 1,
			BaseSHA: corpusBaseSHA, HeadSHA: "deadbeef", RequestedAt: f.at.Add(2 * time.Minute),
		}); err != nil {
			return err
		}
		return tx.PutReviewFailure(ctx, domain.ReviewFailure{
			InvocationID: "review-finished-1", RunID: "run-finished", Round: 1,
			BaseSHA: corpusBaseSHA, HeadSHA: "deadbeef", Class: domain.ReviewFailureConfiguration,
			Reason: "no diff", ObservedAt: f.at.Add(3 * time.Minute),
		})
	})

	readReplacementTask := func(taskID domain.TaskID, commandID string) signet.TaskSnapshot {
		t.Helper()
		_, err := f.service.Submit(ctx, signet.ClientCommand{
			CommandID: commandID, DeviceID: "device-1", Kind: domain.CommandKindStopTask,
			ExpectedEntityVersion: 1,
			StopTask: signet.StopTaskPayload{
				TaskID: taskID, ProjectID: "proj-1", ExpectedSyncEpoch: "stale-epoch",
			},
		})
		var stale *signet.StaleTaskError
		if !errors.As(err, &stale) {
			t.Fatalf("Submit stale stop_task = %v, want *StaleTaskError", err)
		}
		return stale.ReplacementTask
	}

	readAll := func(commandID string) (
		bootRunningRun, bootFinishedRun, bootRunningTask domain.Digest,
		listRunningRun, listFinishedRun, getRunningRun, getFinishedRun, replacementTask domain.Digest,
	) {
		t.Helper()
		boot, err := f.service.Bootstrap(ctx)
		if err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}
		runs, err := f.service.ListRuns(ctx)
		if err != nil {
			t.Fatalf("ListRuns: %v", err)
		}
		gotRunning, err := f.service.GetRun(ctx, "run-running")
		if err != nil {
			t.Fatalf("GetRun running: %v", err)
		}
		gotFinished, err := f.service.GetRun(ctx, "run-finished")
		if err != nil {
			t.Fatalf("GetRun finished: %v", err)
		}
		replacement := readReplacementTask(runningTaskID, commandID)
		return requireValidDigest(t, "boot running", runSnapshotByID(t, boot.Runs, "run-running").ContentDigest),
			requireValidDigest(t, "boot finished", runSnapshotByID(t, boot.Runs, "run-finished").ContentDigest),
			requireValidDigest(t, "boot task", taskSnapshotByID(t, boot.Tasks, runningTaskID).ContentDigest),
			requireValidDigest(t, "list running", runSnapshotByID(t, runs, "run-running").ContentDigest),
			requireValidDigest(t, "list finished", runSnapshotByID(t, runs, "run-finished").ContentDigest),
			requireValidDigest(t, "get running", gotRunning.ContentDigest),
			requireValidDigest(t, "get finished", gotFinished.ContentDigest),
			requireValidDigest(t, "replacement task", replacement.ContentDigest)
	}

	bRun1, bFin1, bTask1, lRun1, lFin1, gRun1, gFin1, rTask1 := readAll("stop-stale-1")
	if bRun1 != lRun1 || bRun1 != gRun1 {
		t.Fatalf("running run digests disagree: boot=%s list=%s get=%s", bRun1, lRun1, gRun1)
	}
	if bFin1 != lFin1 || bFin1 != gFin1 {
		t.Fatalf("finished run digests disagree: boot=%s list=%s get=%s", bFin1, lFin1, gFin1)
	}
	if bTask1 != rTask1 {
		t.Fatalf("task digests disagree: boot=%s replacement=%s", bTask1, rTask1)
	}

	now = now.Add(2 * time.Hour)
	bRun2, bFin2, bTask2, lRun2, lFin2, gRun2, gFin2, rTask2 := readAll("stop-stale-2")
	if bRun2 != bRun1 || lRun2 != bRun1 || gRun2 != bRun1 {
		t.Errorf("running run digest moved with clock: before=%s after=(%s,%s,%s)", bRun1, bRun2, lRun2, gRun2)
	}
	if bFin2 != bFin1 || lFin2 != bFin1 || gFin2 != bFin1 {
		t.Errorf("finished run digest moved with clock: before=%s after=(%s,%s,%s)", bFin1, bFin2, lFin2, gFin2)
	}
	if bTask2 != bTask1 || rTask2 != bTask1 {
		t.Errorf("task digest moved with clock: before=%s after=(%s,%s)", bTask1, bTask2, rTask2)
	}
}
