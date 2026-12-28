package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const deleteTestSecondLabel = "freeside-second"

var deleteTestIssue = domain.SpecificationSource{
	Kind: domain.SpecificationSourceIssueSubject,
	IssueSubject: &domain.IssueSubjectRef{
		Repo: intakeIntRepo, RepositoryID: intakeIntRepoID, IssueNumber: intakeIntIssue,
	},
}

type deleteFixture struct {
	st         *Store
	taskID     domain.TaskID
	occurrence domain.IntakeOccurrence
	proposal   domain.ItemID
	notice     domain.ItemID
	schedule   domain.ScheduleID
	now        time.Time
}

func (f deleteFixture) runID() domain.RunID { return f.occurrence.Admission.Subject.SpecificationRunID }

func deleteTestNotice(t *testing.T, id domain.ItemID, taskID domain.TaskID) domain.AttentionItem {
	t.Helper()
	posture := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: "project-1", Type: domain.AttentionSystemHealth,
		Subject:  domain.Subject{Type: domain.SubjectTask, ID: domain.SubjectID(taskID), TaskID: &taskID},
		Priority: domain.PriorityNormal, Reason: "The task needs attention.",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge}, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
		HealthDiagnostic: &domain.HealthDiagnostic{Code: "work_held", Impairs: domain.ImpairedCapabilityNone},
		Posture:          &posture,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func seedDeleteFixture(t *testing.T) deleteFixture {
	t.Helper()
	ctx := t.Context()
	f := deleteFixture{
		st: openTestStore(t), notice: "task-notice", schedule: "schedule-deadline",
		now: intakeIntTS.Add(time.Hour),
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		task, err := tx.GetOrCreateTask(ctx, "project-1", deleteTestIssue)
		if err != nil {
			return err
		}
		f.taskID = task.ID
		f.occurrence = seedBoundIntakeOccurrenceOfTask(t, ctx, tx, task.ID)
		f.proposal = domain.ItemID(f.occurrence.Admission.ProposalInstanceID)
		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeIntRepo, intakeIntRepoID, intakeIntIssue,
			deleteTestSecondLabel, intakeIntTS); err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, deleteTestNotice(t, f.notice, task.ID)); err != nil {
			return err
		}
		runID, version, fireAt := f.runID(), 1, f.now.Add(time.Hour)
		policyDigest := f.occurrence.Admission.Subject.ResolvedPolicyDigest
		schedule, err := domain.NewSchedule(domain.ScheduleInput{
			ID: f.schedule, ProjectID: "project-1", Kind: domain.SchedulePRChecksDeadline,
			Subject: domain.ScheduleSubject{
				Type: domain.ScheduleSubjectAttentionItem, ItemID: &f.notice, ItemVersion: &version,
			},
			RunID: &runID, PolicyDigest: &policyDigest, CreatedAt: intakeIntTS, FireAt: &fireAt,
		})
		if err != nil {
			return err
		}
		if err := tx.PutSchedule(ctx, schedule); err != nil {
			return err
		}
		_, err = tx.CreatePendingScheduleOccurrence(ctx, domain.ScheduleOccurrence{
			ScheduleID: f.schedule, Generation: 1, NominalFireAt: fireAt,
			Status: domain.OccurrencePending, CreatedAt: f.now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f deleteFixture) start(t *testing.T) deleteFixture {
	t.Helper()
	if err := f.st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordTaskStart(t.Context(), f.runID(), f.now)
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f deleteFixture) deleteRequest(t *testing.T, commandID string) domain.DeleteTaskRequest {
	t.Helper()
	state, err := f.st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return domain.DeleteTaskRequest{
		CommandID: commandID, DeviceID: "device-1", TaskID: f.taskID, ProjectID: "project-1",
		ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
	}
}

func (f deleteFixture) delete(t *testing.T, request domain.DeleteTaskRequest) (domain.DeleteTaskReceipt, Snapshot, error) {
	t.Helper()
	var receipt domain.DeleteTaskReceipt
	var snap Snapshot
	err := f.st.Write(t.Context(), func(tx *WriteTx) error {
		var err error
		receipt, snap, err = tx.DeleteTask(t.Context(), request, f.now)
		return err
	})
	return receipt, snap, err
}

func (f deleteFixture) mustDelete(t *testing.T, commandID string) domain.DeleteTaskReceipt {
	t.Helper()
	receipt, _, err := f.delete(t, f.deleteRequest(t, commandID))
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func (f deleteFixture) acknowledgement(t *testing.T, requestID string, state domain.TaskCancellationState) domain.TaskCancellationAcknowledgement {
	t.Helper()
	var cancellation domain.TaskCancellation
	if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
		var err error
		cancellation, err = tx.GetTaskCancellation(t.Context(), requestID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return domain.TaskCancellationAcknowledgement{
		ID: requestID + string(state), RequestID: requestID, TargetDigest: cancellation.TargetDigest, State: state,
		EvidenceDigest: cancellation.TargetDigest, RecordedAt: f.now.Add(time.Minute),
	}
}

func (f deleteFixture) acknowledge(t *testing.T, requestID string, state domain.TaskCancellationState) {
	t.Helper()
	ack := f.acknowledgement(t, requestID, state)
	if err := f.st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(t.Context(), ack)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type deleteState struct {
	deletedBy       string
	pending, wip    bool
	proposal, other domain.ItemStatus
	first, second   domain.IntakeOccurrenceState
	schedule        domain.ScheduleStatus
	occurrences     int
}

func (f deleteFixture) state(t *testing.T) deleteState {
	t.Helper()
	ctx := t.Context()
	var got deleteState
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		task, err := tx.GetTask(ctx, f.taskID)
		if err != nil {
			return err
		}
		got.wip = domain.TaskWIP(task)
		if got.pending, err = tx.TaskDeletionPending(ctx, task); err != nil {
			return err
		}
		if deletion, err := tx.GetTaskDeletion(ctx, f.taskID); err == nil {
			got.deletedBy = deletion.CommandID
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		for id, status := range map[domain.ItemID]*domain.ItemStatus{f.proposal: &got.proposal, f.notice: &got.other} {
			item, err := tx.GetAttentionItem(ctx, id)
			if err != nil {
				return err
			}
			*status = item.Status
		}
		for label, state := range map[string]*domain.IntakeOccurrenceState{intakeIntLabel: &got.first, deleteTestSecondLabel: &got.second} {
			occurrence, err := tx.GetIntakeOccurrence(ctx, intakeIntRepoID, intakeIntIssue, label, 1)
			if err != nil {
				return err
			}
			*state = occurrence.State
		}
		schedule, err := tx.GetSchedule(ctx, f.schedule)
		if err != nil {
			return err
		}
		got.schedule = schedule.Status
		pending, err := tx.ListPendingScheduleOccurrences(ctx)
		got.occurrences = len(pending)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func deletedState(commandID string) deleteState {
	return deleteState{
		deletedBy: commandID, proposal: domain.StatusSuperseded, other: domain.StatusSuperseded,
		first: domain.IntakeOccurrenceReleased, second: domain.IntakeOccurrenceReleased,
		schedule: domain.ScheduleResolved,
	}
}

func liveState(wip, pending bool) deleteState {
	return deleteState{
		wip: wip, pending: pending, proposal: domain.StatusOpen, other: domain.StatusOpen,
		first: domain.IntakeOccurrencePresent, second: domain.IntakeOccurrencePresent,
		schedule: domain.ScheduleArmed, occurrences: 1,
	}
}

func TestDeleteTaskCommitsAnUnstartedTaskAtOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t)
	request := f.deleteRequest(t, "delete-1")
	stale := request
	stale.ExpectedEntityVersion += 100
	if _, _, err := f.delete(t, stale); !errors.Is(err, ErrCancellationBinding) {
		t.Fatalf("delete at an unseen revision = %v, want ErrCancellationBinding", err)
	}
	receipt, snap, err := f.delete(t, request)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.CancellationRequestID != nil {
		t.Fatalf("immediate delete names cancellation %q", *receipt.CancellationRequestID)
	}
	if got := f.state(t); got != deletedState("delete-1") {
		t.Fatalf("after delete = %+v", got)
	}
	replayed, replayedSnap, err := f.delete(t, request)
	if err != nil || !reflect.DeepEqual(replayed, receipt) || replayedSnap != snap {
		t.Fatalf("replay = %+v @ %+v, %v; want %+v @ %+v", replayed, replayedSnap, err, receipt, snap)
	}

	late := f.deleteRequest(t, "late-1")
	for name, command := range map[string]func(*WriteTx) error{
		"delete": func(tx *WriteTx) error {
			_, _, err := tx.DeleteTask(ctx, late, f.now)
			return err
		},
		"stop": func(tx *WriteTx) error {
			_, _, err := tx.StopTask(ctx, domain.StopTaskRequest(late), f.now)
			return err
		},
		"complete": func(tx *WriteTx) error {
			_, _, err := tx.CompleteTask(ctx, domain.CompleteTaskRequest(late), f.now)
			return err
		},
	} {
		if err := f.st.Write(ctx, command); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of a deleted task = %v, want ErrNotFound", name, err)
		}
	}

	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		for _, label := range []string{intakeIntLabel, deleteTestSecondLabel} {
			next, allocated, err := tx.AllocateNextIntakeOccurrence(ctx, intakeIntRepo, intakeIntRepoID, intakeIntIssue, label, f.now)
			if err != nil {
				return err
			}
			if !allocated || next.Ordinal != 2 {
				t.Errorf("label %s intake after the delete = ordinal %d, allocated %v; want a new ordinal 2", label, next.Ordinal, allocated)
			}
		}
		fresh, err := tx.GetOrCreateTask(ctx, "project-1", deleteTestIssue)
		if err != nil {
			return err
		}
		if fresh.ID == f.taskID {
			t.Error("intake after the delete reused the deleted task")
		}
		if err := tx.PutRun(ctx, domain.Run{
			ID: "fresh-run", TaskID: fresh.ID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		return tx.AdmitTaskStart(ctx, "fresh-run", f.now, 1)
	}); err != nil {
		t.Fatal(err)
	}
	report, err := f.st.DecodeStoredRows(ctx)
	if err != nil || len(report.Failed) != 0 {
		t.Fatalf("stored rows after the delete: failed %v, %v", report.Failed, err)
	}
}

func TestDeletedTaskFencesEveryAdvance(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t)
	f.mustDelete(t, "delete-1")
	for name, write := range map[string]func(*WriteTx) error{
		"run stage": func(tx *WriteTx) error {
			run, err := tx.GetRun(ctx, f.runID())
			if err != nil {
				return err
			}
			run.Stages = append(run.Stages, domain.Stage{ID: "stage-1", RunID: run.ID, Name: "specify"})
			return tx.PutRun(ctx, run)
		},
		"new run": func(tx *WriteTx) error {
			return tx.PutRun(ctx, domain.Run{
				ID: "late-run", TaskID: f.taskID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
			})
		},
		"admitted start": func(tx *WriteTx) error { return tx.AdmitTaskStart(ctx, f.runID(), f.now, 1) },
		"start":          func(tx *WriteTx) error { return tx.RecordTaskStart(ctx, f.runID(), f.now) },
		"start after release": func(tx *WriteTx) error {
			return tx.RecordTaskStartAfterRelease(ctx, f.runID(), f.now)
		},
		"item naming no run": func(tx *WriteTx) error {
			return tx.PutAttentionItem(ctx, deleteTestNotice(t, "late-notice", f.taskID))
		},
		"run item": func(tx *WriteTx) error {
			item := attentionItemForRun(t, "late-item", f.runID())
			item.ProjectID = "project-1"
			return tx.PutAttentionItem(ctx, item)
		},
		"proposal": func(tx *WriteTx) error {
			return tx.RequireProposalWorkflowOpen(ctx, f.occurrence.Admission.ProposalInstanceID)
		},
	} {
		if err := f.st.Write(ctx, write); !errors.Is(err, ErrTaskDeleted) || !errors.Is(err, ErrTaskWorkflowClosed) {
			t.Errorf("%s on a deleted task = %v, want ErrTaskDeleted", name, err)
		}
	}
}

func (f deleteFixture) recordMerge(t *testing.T, tx *WriteTx, at time.Time) error {
	t.Helper()
	ctx := t.Context()
	unit := f.occurrence.Admission.Subject.WorkUnitID
	b := domain.WorkUnitPRBinding{
		UnitID: unit, Repo: intakeIntRepo, RepositoryID: intakeIntRepoID, PRNumber: 9,
		BaseRef: "main", HeadSHA: "cafebabe", RecordedAt: f.now,
	}
	if err := tx.RecordWorkUnitPRBinding(ctx, b); err != nil {
		return err
	}
	pull := domain.PullMergeFact{
		Repo: b.Repo, RepositoryID: b.RepositoryID, PRNumber: b.PRNumber, State: domain.PullRequestClosed,
		Merged: true, MergeCommitSHA: "0123456789012345678901234567890123456789",
		BaseRef: b.BaseRef, HeadSHA: b.HeadSHA, ObservedAt: at,
	}
	if _, err := tx.AppendPullMergeFact(ctx, pull); err != nil {
		return err
	}
	return tx.RecordWorkUnitCompletion(ctx, domain.WorkUnitCompletion{
		UnitID: unit, Criterion: domain.CompletionBoundPRMerged, PRNumber: b.PRNumber,
		MergeCommitSHA: pull.MergeCommitSHA, RecordedAt: at,
	})
}

func TestDeletedTaskStillRecordsALateMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t).start(t)
	receipt := f.mustDelete(t, "delete-1")
	f.acknowledge(t, *receipt.CancellationRequestID, domain.TaskCancellationConfirmed)
	unitID := f.occurrence.Admission.Subject.WorkUnitID
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := f.recordMerge(t, tx, f.now.Add(time.Hour)); err != nil {
			return err
		}
		return tx.RecordTaskCompletion(ctx, f.runID(), unitID, f.now.Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	task, err := readTask(t, f.st, f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	if last := task.LifecycleFacts[len(task.LifecycleFacts)-1]; last.Kind != domain.TaskLifecycleCompleted {
		t.Fatalf("facts after the late merge = %+v", task.LifecycleFacts)
	}
	if got := f.state(t); got != deletedState("delete-1") {
		t.Fatalf("after the late merge = %+v", got)
	}
}

func TestDeleteTaskWaitsForTheStopThatEndsItsWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t).start(t)
	var stop domain.StopTaskReceipt
	stopRequest := domain.StopTaskRequest(f.deleteRequest(t, "stop-1"))
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		var err error
		stop, _, err = tx.StopTask(ctx, stopRequest, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.acknowledge(t, stop.Cancellation.RequestID, domain.TaskCancellationFailed)
	if got := f.state(t); got != liveState(true, false) {
		t.Fatalf("stop alone = %+v", got)
	}
	first := f.mustDelete(t, "delete-1")
	if first.CancellationRequestID == nil || *first.CancellationRequestID != stop.Cancellation.RequestID {
		t.Fatalf("delete during a failed stop names %v, want %q", first.CancellationRequestID, stop.Cancellation.RequestID)
	}
	if got := f.state(t); got != liveState(true, true) {
		t.Fatalf("pending delete = %+v", got)
	}
	complete := domain.CompleteTaskRequest(f.deleteRequest(t, "complete-1"))
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if _, _, err := tx.CompleteTask(ctx, complete, f.now); !errors.Is(err, ErrCancellationBinding) {
			t.Errorf("complete during a pending delete = %v, want ErrCancellationBinding", err)
		}
		released, err := tx.ReleaseTaskStart(ctx, f.taskID, f.now)
		if released {
			t.Error("a pending delete let its task release the start")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		unitID := f.occurrence.Admission.Subject.WorkUnitID
		if err := f.recordMerge(t, tx, f.now); err != nil {
			return err
		}
		return tx.RecordTaskCompletion(ctx, f.runID(), unitID, f.now)
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t); got != liveState(false, true) {
		t.Fatalf("merge during the teardown = %+v", got)
	}
	second := f.mustDelete(t, "delete-2")
	if second.CancellationRequestID == nil || *second.CancellationRequestID != stop.Cancellation.RequestID {
		t.Fatalf("second delete names %v, want the running teardown %q", second.CancellationRequestID, stop.Cancellation.RequestID)
	}
	if got := f.state(t); got != liveState(false, true) {
		t.Fatalf("second delete = %+v", got)
	}

	lateFailure := errors.New("late failure")
	ack := f.acknowledgement(t, stop.Cancellation.RequestID, domain.TaskCancellationConfirmed)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if _, err := tx.AcknowledgeTaskCancellation(ctx, ack); err != nil {
			return err
		}
		return lateFailure
	}); !errors.Is(err, lateFailure) {
		t.Fatal(err)
	}
	if got := f.state(t); got != liveState(false, true) {
		t.Fatalf("rolled-back confirmation = %+v", got)
	}
	f.acknowledge(t, stop.Cancellation.RequestID, domain.TaskCancellationConfirmed)
	if got := f.state(t); got != deletedState("delete-1") {
		t.Fatalf("confirmed delete = %+v", got)
	}
}

func TestDeleteTaskRefusesDuringAPendingCompletion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t).start(t)
	complete := domain.CompleteTaskRequest(f.deleteRequest(t, "complete-1"))
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.CompleteTask(ctx, complete, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.delete(t, f.deleteRequest(t, "delete-1")); !errors.Is(err, ErrCancellationBinding) {
		t.Fatalf("delete during a pending completion = %v, want ErrCancellationBinding", err)
	}
	if got := f.state(t); got != liveState(true, false) {
		t.Fatalf("refused delete = %+v", got)
	}
}

func TestAbandonEndsAPendingDeleteAndTheNextDeleteCommitsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t).start(t)
	pending := f.mustDelete(t, "delete-1")
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutTaskAttentionItem(ctx, deleteTestNotice(t, "run-notice", f.taskID), f.runID()); err != nil {
			return err
		}
		_, err := tx.AbandonTask(ctx, f.taskID, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.acknowledge(t, *pending.CancellationRequestID, domain.TaskCancellationConfirmed)
	if got := f.state(t); got != liveState(false, false) {
		t.Fatalf("after abandon = %+v", got)
	}
	receipt := f.mustDelete(t, "delete-2")
	if receipt.CancellationRequestID != nil {
		t.Fatalf("delete after abandon names cancellation %q", *receipt.CancellationRequestID)
	}
	if got := f.state(t); got != deletedState("delete-2") {
		t.Fatalf("delete after abandon = %+v", got)
	}
}

func TestDeleteTaskExpiresItemsAClosedEpisodeOwns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	f := deleteFixture{st: s, now: now}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		task, err := tx.getOrCreateTask(ctx, "project-1", "fixture", nil, now)
		if err != nil {
			return err
		}
		f.taskID = task.ID
		if err := tx.PutRun(ctx, domain.Run{
			ID: "run", TaskID: task.ID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		if err := tx.RecordTaskStart(ctx, "run", now); err != nil {
			return err
		}
		if err := tx.PutTaskAttentionItem(ctx, deleteTestNotice(t, "run-notice", task.ID), "run"); err != nil {
			return err
		}
		if _, err := tx.AbandonTask(ctx, task.ID, now); err != nil {
			return err
		}
		_, _, err = tx.CloseTaskWorkflow(ctx, task.ID, 1, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.mustDelete(t, "delete-1")
	if err := s.Read(ctx, func(tx *ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, "run-notice")
		if err != nil {
			return err
		}
		if item.Status != domain.StatusExpired || item.Conclusion == nil || item.Conclusion.Reason != taskDeletedItemReason {
			t.Errorf("closed episode's item = %s, %+v", item.Status, item.Conclusion)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteTaskLeavesAnotherTasksIntakeAndItems(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := seedDeleteFixture(t)
	owner := f
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		other, err := tx.getOrCreateTask(ctx, "project-1", "other", nil, f.now)
		if err != nil {
			return err
		}
		other.SubmittedIssue = deleteTestIssue.IssueSubject
		f.taskID = other.ID
		if _, err := tx.PutTaskDeleteCommand(ctx, domain.DeleteTaskReceipt{DeleteTaskRequest: domain.DeleteTaskRequest{
			CommandID: "delete-other", DeviceID: "device-1", TaskID: other.ID, ProjectID: "project-1",
			ExpectedSyncEpoch: "epoch", ExpectedEntityVersion: 1,
		}}); err != nil {
			return err
		}
		return tx.commitTaskDeletion(ctx, other, "delete-other", f.now)
	}); err != nil {
		t.Fatal(err)
	}
	want := liveState(false, false)
	want.second = domain.IntakeOccurrenceReleased
	if got := owner.state(t); got != want {
		t.Fatalf("other task's delete left %+v, want %+v", got, want)
	}
}
