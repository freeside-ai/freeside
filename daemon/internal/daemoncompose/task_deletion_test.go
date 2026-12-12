package daemoncompose

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func deleteTestTask(t *testing.T, st *store.Store, commandID string, taskID domain.TaskID, project domain.ProjectID, now time.Time) {
	t.Helper()
	ctx := t.Context()
	state, err := st.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		receipt, _, err := tx.DeleteTask(ctx, domain.DeleteTaskRequest{
			CommandID: commandID, DeviceID: "device-1", TaskID: taskID, ProjectID: project,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, now)
		if err == nil && receipt.CancellationRequestID != nil {
			t.Errorf("delete of task %s waits for cancellation %s", taskID, *receipt.CancellationRequestID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func runTask(t *testing.T, st *store.Store, runID domain.RunID) domain.Task {
	t.Helper()
	var task domain.Task
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		task, err = tx.GetTask(t.Context(), run.TaskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return task
}

func openItems(t *testing.T, st *store.Store) []domain.ItemID {
	t.Helper()
	var open []domain.ItemID
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(t.Context())
		for _, item := range items {
			if item.Value.Status == domain.StatusOpen {
				open = append(open, item.Value.ID)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return open
}

func TestDeletedTaskPullRequestIsWatchedForCompletionOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(*testing.T, *store.Store) domain.AttentionItem
	}{
		{name: "ready item", seed: func(t *testing.T, st *store.Store) domain.AttentionItem {
			item := capturedRun(t, st)
			armActiveTestSchedules(t, st, item)
			return item
		}},
		{name: "held item", seed: func(t *testing.T, st *store.Store) domain.AttentionItem {
			issue := 443
			return heldRun(t, st, true, &issue)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := schedTestStore(t)
			item := tc.seed(t, st)
			runID := *item.Subject.RunID
			task := runTask(t, st, runID)
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				if err := tx.RecordTaskStart(ctx, runID, activeResourceTestTime.Add(-time.Hour)); err != nil {
					return err
				}
				_, err := tx.AbandonTask(ctx, task.ID, activeResourceTestTime.Add(-30*time.Minute))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			deleteTestTask(t, st, "delete-watched", task.ID, item.ProjectID, activeResourceTestTime)
			if got := readActiveItem(t, st, item.ID); got.Status == domain.StatusOpen {
				t.Fatalf("item stayed open after the delete: %+v", got)
			}

			merged, polls := false, 0
			reconciler := ActiveResourceReconciler{
				Store: st,
				Pull: func(context.Context, string, int) (publish.PullObservation, error) {
					polls++
					if !merged {
						return exactPull("open", false), nil
					}
					return exactPull("closed", true), nil
				},
				issue: func(context.Context, string, int) (publish.IssueObservation, error) {
					return publish.IssueObservation{Number: 443, State: "closed", ClosedByCommitSHA: "deadbeef"}, nil
				},
				Now: func() time.Time { return activeResourceTestTime.Add(time.Minute) },
			}
			if failures, err := reconcileActiveResource(&reconciler, ctx); err != nil || len(failures) != 0 {
				t.Fatalf("open pull request Reconcile = %v, %v", failures, err)
			}
			if polls != 1 {
				t.Fatalf("open pull request polls = %d, want 1", polls)
			}
			merged = true
			if failures, err := reconcileActiveResource(&reconciler, ctx); err != nil || len(failures) != 0 {
				t.Fatalf("late merge Reconcile = %v, %v", failures, err)
			}
			pulls, issues, completion := readCaptureState(t, st)
			if len(issues) != 1 || completion == nil || len(pulls) == 0 || !pulls[len(pulls)-1].Merged {
				t.Fatalf("late merge capture = %v %v %v", pulls, issues, completion)
			}
			facts := runTask(t, st, runID).LifecycleFacts
			if facts[len(facts)-1].Kind != domain.TaskLifecycleCompleted {
				t.Fatalf("late merge left no completion fact: %+v", facts)
			}
			if open := openItems(t, st); len(open) != 0 {
				t.Fatalf("a deleted task's merge raised items %v", open)
			}
			polls = 0
			if failures, err := reconcileActiveResource(&reconciler, ctx); err != nil || len(failures) != 0 {
				t.Fatalf("settled Reconcile = %v, %v", failures, err)
			}
			if open := openItems(t, st); len(open) != 0 {
				t.Fatalf("a settled pass raised items %v", open)
			}
		})
	}
}

func TestDeletedTaskPullRequestClosedWithoutMergeRaisesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	issue := 443
	item := heldRun(t, st, true, &issue)
	deleteTestTask(t, st, "delete-unmerged", runTask(t, st, *item.Subject.RunID).ID, item.ProjectID, activeResourceTestTime)
	reconciler := ActiveResourceReconciler{
		Store: st,
		Pull: func(context.Context, string, int) (publish.PullObservation, error) {
			return exactPull("closed", false), nil
		},
		issue: func(context.Context, string, int) (publish.IssueObservation, error) {
			return publish.IssueObservation{Number: 443, State: "closed"}, nil
		},
		Now: func() time.Time { return activeResourceTestTime.Add(time.Minute) },
	}
	for range 2 {
		if failures, err := reconcileActiveResource(&reconciler, ctx); err != nil || len(failures) != 0 {
			t.Fatalf("Reconcile = %v, %v", failures, err)
		}
	}
	if open := openItems(t, st); len(open) != 0 {
		t.Fatalf("a deleted task's closed pull request raised items %v", open)
	}
}
