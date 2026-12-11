package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTaskDeletionRoundTripsAndRetiresTheIntakeKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	submission := seedManualSubmissionTarget(t, ctx, st)
	issue := domain.SpecificationSource{
		Kind:         domain.SpecificationSourceIssueSubject,
		IssueSubject: &domain.IssueSubjectRef{Repo: originTestRepository, RepositoryID: originTestRepositoryID, IssueNumber: 7},
	}
	var issueTask, submittedTask domain.Task
	if err := st.Write(ctx, func(tx *WriteTx) error {
		var err error
		if issueTask, err = tx.GetOrCreateTask(ctx, "proj-1", issue); err != nil {
			return err
		}
		submittedTask, err = tx.AcceptManualSubmission(ctx, submission)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state, err := st.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stop domain.StopTaskReceipt
	if err := st.Write(ctx, func(tx *WriteTx) error {
		stop, _, err = tx.StopTask(ctx, domain.StopTaskRequest{
			CommandID: "stop-1", DeviceID: "device-1", TaskID: issueTask.ID, ProjectID: "proj-1",
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pending := domain.DeleteTaskReceipt{
		DeleteTaskRequest: domain.DeleteTaskRequest{
			CommandID: "delete-pending", DeviceID: "device-1", TaskID: issueTask.ID, ProjectID: "proj-1",
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		},
		CancellationRequestID: &stop.Cancellation.RequestID,
	}
	committed := domain.DeleteTaskReceipt{DeleteTaskRequest: domain.DeleteTaskRequest{
		CommandID: "delete-committed", DeviceID: "device-1", TaskID: submittedTask.ID, ProjectID: "proj-1",
		ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
	}}
	deletedAt := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, receipt := range []domain.DeleteTaskReceipt{pending, committed} {
			if _, err := tx.PutTaskDeleteCommand(ctx, receipt); err != nil {
				return err
			}
			if _, err := tx.PutTaskDeleteCommand(ctx, receipt); err != nil {
				return err
			}
			if err := tx.RecordTaskDeletion(ctx, domain.TaskDeletion{
				TaskID: receipt.TaskID, CommandID: receipt.CommandID, DeletedAt: deletedAt,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.Read(ctx, func(tx *ReadTx) error {
		for _, want := range []domain.DeleteTaskReceipt{pending, committed} {
			got, _, err := tx.GetTaskDeleteCommand(ctx, want.CommandID)
			if err != nil {
				return err
			}
			if !deleteTaskReceiptsEqual(got, want) {
				t.Errorf("delete command %s = %+v, want %+v", want.CommandID, got, want)
			}
			deletion, err := tx.GetTaskDeletion(ctx, want.TaskID)
			if err != nil {
				return err
			}
			if deletion != (domain.TaskDeletion{TaskID: want.TaskID, CommandID: want.CommandID, DeletedAt: deletedAt}) {
				t.Errorf("deletion of %s = %+v", want.TaskID, deletion)
			}
			if _, err := tx.GetTask(ctx, want.TaskID); err != nil {
				t.Errorf("deleted task %s read: %v", want.TaskID, err)
			}
		}
		tasks, err := tx.ListTasks(ctx)
		if err != nil {
			return err
		}
		listed := func(id domain.TaskID) bool {
			return slices.ContainsFunc(tasks, func(task Snapshotted[domain.Task]) bool { return task.Value.ID == id })
		}
		if !listed(issueTask.ID) || !listed(submittedTask.ID) {
			t.Errorf("ListTasks left out a deleted task")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.Write(ctx, func(tx *WriteTx) error {
		changed := committed
		changed.ExpectedEntityVersion++
		if _, err := tx.PutTaskDeleteCommand(ctx, changed); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("changed replay of a delete command = %v, want ErrImmutableConflict", err)
		}
		stopNamed := committed
		stopNamed.CommandID = "stop-1"
		if _, err := tx.PutTaskDeleteCommand(ctx, stopNamed); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("delete command reusing a stop command's ID = %v, want ErrImmutableConflict", err)
		}
		if _, _, err := tx.StopTask(ctx, domain.StopTaskRequest{
			CommandID: "delete-pending", DeviceID: "device-1", TaskID: issueTask.ID, ProjectID: "proj-1",
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, time.Now().UTC()); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("stop command reusing a delete command's ID = %v, want ErrImmutableConflict", err)
		}
		again := committed
		again.CommandID = "delete-again"
		if _, err := tx.PutTaskDeleteCommand(ctx, again); err != nil {
			return err
		}
		if err := tx.RecordTaskDeletion(ctx, domain.TaskDeletion{
			TaskID: submittedTask.ID, CommandID: again.CommandID, DeletedAt: deletedAt,
		}); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("second deletion of one task = %v, want ErrImmutableConflict", err)
		}
		recreated, err := tx.GetOrCreateTask(ctx, "proj-1", issue)
		if err != nil {
			return err
		}
		if recreated.ID == issueTask.ID {
			t.Errorf("GetOrCreateTask after the delete returned the deleted task %s", issueTask.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	report, err := st.DecodeStoredRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Failed) != 0 {
		t.Fatalf("stored rows failed to decode: %v", report.Failed)
	}
}
