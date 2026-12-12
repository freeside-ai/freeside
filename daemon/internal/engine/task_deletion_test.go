package engine

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func deleteEngineTask(t *testing.T, st *store.Store, commandID string, taskID domain.TaskID) domain.DeleteTaskReceipt {
	t.Helper()
	ctx := t.Context()
	state, err := st.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var receipt domain.DeleteTaskReceipt
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		receipt, _, err = tx.DeleteTask(ctx, domain.DeleteTaskRequest{
			CommandID: commandID, DeviceID: "device-1", TaskID: taskID, ProjectID: task.ProjectID,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func engineTaskDeleted(t *testing.T, st *store.Store, taskID domain.TaskID) bool {
	t.Helper()
	var deleted bool
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		deleted, err = tx.TaskDeleted(t.Context(), taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return deleted
}

func TestTaskDeletionCommitsOnlyAfterTeardownIsProven(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := watchTestStore(t)
		taskID := cancelledTaskFixture(t, st, 1, true).Target.TaskID
		if receipt := deleteEngineTask(t, st, "delete-running", taskID); receipt.CancellationRequestID == nil {
			t.Fatal("delete of a running task names no cancellation")
		}
		const refusal = "fixture task outside runtime coverage"
		e := &Engine{store: st}
		e.cancellation.runtime = TaskCancellationRuntime{
			Timeout: time.Second,
			StopRun: func(context.Context, domain.Run, []domain.ReviewRequestRecord) ([]string, error) {
				return nil, errors.New(refusal)
			},
			Unprovable: func(context.Context, domain.TaskID) (string, error) { return refusal, nil },
		}
		reconcileTaskStopPasses(t, e, 3)
		if task := cancellationTask(t, st, taskID); engineTaskDeleted(t, st, taskID) ||
			task.Cancellation.State != domain.TaskCancellationFailed || !domain.TaskWIP(task) {
			t.Fatalf("unproven teardown let the delete through: %+v", task)
		}
		if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
			_, err := tx.AbandonTask(t.Context(), taskID, time.Now().UTC())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if engineTaskDeleted(t, st, taskID) {
			t.Fatal("abandoning a task carried out its pending delete")
		}
		if receipt := deleteEngineTask(t, st, "delete-abandoned", taskID); receipt.CancellationRequestID != nil ||
			!engineTaskDeleted(t, st, taskID) {
			t.Fatalf("delete of an abandoned task = %+v, want it done at once", receipt)
		}
	})
}

func TestTaskDeletionCommitsWithItsTeardown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := watchTestStore(t)
		taskID := cancelledTaskFixture(t, st, 1, true).Target.TaskID
		deleteEngineTask(t, st, "delete-running", taskID)
		e := &Engine{store: st}
		e.cancellation.runtime = TaskCancellationRuntime{
			Timeout: time.Second,
			StopRun: func(context.Context, domain.Run, []domain.ReviewRequestRecord) ([]string, error) { return nil, nil },
		}
		reconcileTaskStopPasses(t, e, 3)
		if task := cancellationTask(t, st, taskID); !engineTaskDeleted(t, st, taskID) || domain.TaskWIP(task) {
			t.Fatalf("proven teardown left the delete pending: %+v", task)
		}
	})
}

func TestAFailedDeletionCommitHoldsBackOnlyItsTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "store.db")
		st := storetest.Open(t, path, store.Options{})
		defer func() { _ = st.Close() }()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		first := cancelledTaskFixture(t, st, 1, true).Target.TaskID
		second := cancelledTaskFixture(t, st, 2, true).Target.TaskID
		for _, id := range []domain.TaskID{first, second} {
			deleteEngineTask(t, st, "delete-"+string(id), id)
		}
		if _, err := db.ExecContext(t.Context(), `CREATE TABLE refused_deletions (task_id TEXT NOT NULL);
			CREATE TRIGGER refuse_deletion BEFORE INSERT ON task_deletions
			WHEN NEW.task_id IN (SELECT task_id FROM refused_deletions)
			BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO refused_deletions (task_id) VALUES (?)`, first); err != nil {
			t.Fatal(err)
		}
		stops := make(map[domain.TaskID]int)
		var mu sync.Mutex
		e, logs := taskStopLogEngine(st, TaskCancellationRuntime{
			Timeout: time.Second,
			StopRun: func(_ context.Context, run domain.Run, _ []domain.ReviewRequestRecord) ([]string, error) {
				mu.Lock()
				defer mu.Unlock()
				stops[run.TaskID]++
				return nil, nil
			},
		})
		reconcileTaskStopPasses(t, e, 4)
		if task := cancellationTask(t, st, first); engineTaskDeleted(t, st, first) || !domain.TaskWIP(task) ||
			task.Cancellation.State == domain.TaskCancellationConfirmed {
			t.Fatalf("a refused deletion committed part of its work: %+v", task)
		}
		if !engineTaskDeleted(t, st, second) {
			t.Fatal("one task's refused deletion held back another task's")
		}
		if stops[first] != stops[second] || !strings.Contains(logs.String(), "refused") {
			t.Fatalf("stops = %v, want no retry before the backoff and a logged failure:\n%s", stops, logs)
		}
		if _, err := db.ExecContext(t.Context(), `DROP TRIGGER refuse_deletion`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(taskStopRetryDelay(1))
		reconcileTaskStopPasses(t, e, 3)
		if !engineTaskDeleted(t, st, first) {
			t.Fatal("the deletion didn't commit once its failure cleared")
		}
	})
}

func TestADeletedTaskStartsNoRetry(t *testing.T) {
	t.Parallel()
	f := newProductionAttemptLegacyFixture(t)
	card, snapshot := f.item(t, f.failureItemID())
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: "retry-implementation", DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{ItemID: card.ID, Action: domain.ActionRetry, ItemVersion: card.ItemVersion},
	}); err != nil {
		t.Fatal(err)
	}
	retry := ProductionReattemptSpec{
		ParentRunID: f.run.ID, Reason: "operator retry retry-implementation",
		OperatorCommandID: "retry-implementation", RetryOfInvocationID: f.attempt.InvocationID,
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AbandonTask(t.Context(), f.run.TaskID, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	deleteEngineTask(t, f.store, "delete-retried", f.run.TaskID)
	if _, err := ReattemptProductionRun(t.Context(), f.store, retry); !errors.Is(err, store.ErrTaskDeleted) {
		t.Fatalf("retry of a deleted task = %v, want ErrTaskDeleted", err)
	}
}
