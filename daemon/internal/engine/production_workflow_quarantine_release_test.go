package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestOwnershipRetiresTheMarkerNoticeWithoutAPublicationTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		marker    string
		wantOwned bool
	}{
		"marker removed": {},
		"marker reads again": {
			marker: productionV2RequestJSON(`"invocation_id":"inv-implement-run-release",` +
				`"run_id":"run-release","stage_id":"implement-run-release"`),
			wantOwned: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, st := newQuarantineEngine(t, ctx)
			run := productionOwnershipRun("run-release")
			seedProductionOwnershipRun(t, ctx, st, run)
			if tc.marker != "" {
				seedProductionMarker(t, ctx, st, run.ID, tc.marker)
			}
			if err := recordProductionQuarantine(
				ctx, st, e.signet, productionMarkerQuarantinePrefix, run.ID, run.ProjectID,
				productionQuarantineUnreadable,
			); err != nil {
				t.Fatal(err)
			}

			owned, err := e.ownsProductionRun(ctx, run)
			if err != nil || owned != tc.wantOwned {
				t.Fatalf("ownership = %v, %v; want %v", owned, err, tc.wantOwned)
			}
			if item := requireQuarantineItem(t, ctx, st, run.ID); item.Status != domain.StatusSuperseded {
				t.Fatalf("marker notice after the hold ended = %s, want superseded", item.Status)
			}
		})
	}
}

func productionPublicationCompletionClaimsFixture(
	t *testing.T, runID domain.RunID,
) (*productionPublicationWorkflow, *store.Store, domain.Run) {
	t.Helper()
	ctx := context.Background()
	e, st := newQuarantineEngine(t, ctx)
	run := productionOwnershipRun(runID)
	seedProductionOwnershipRun(t, ctx, st, run)
	if err := recordProductionQuarantine(
		ctx, st, e.signet, productionTaskQuarantinePrefix, runID, run.ProjectID,
		productionQuarantineUnreadableTask,
	); err != nil {
		t.Fatalf("seed task notice: %v", err)
	}
	return &productionPublicationWorkflow{store: st, attention: e.signet}, st, run
}

func productionPublicationCompletionClaimsSeedUnreadableTask(
	t *testing.T, st *store.Store, runID domain.RunID,
) {
	t.Helper()
	ctx := context.Background()
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, productionPublicationTaskKey(runID),
			KindProductionPublicationRequested,
			[]byte(`{"version":"freeside.production-publication/v9"}`))
		return err
	}); err != nil {
		t.Fatalf("seed unreadable task: %v", err)
	}
}

func productionPublicationCompletionClaimsNotice(
	t *testing.T, st *store.Store, runID domain.RunID,
) domain.AttentionItem {
	t.Helper()
	item, found, err := readProductionQuarantineItem(context.Background(), st,
		productionQuarantineOccurrenceID(productionTaskQuarantinePrefix, runID, 1))
	if err != nil || !found {
		t.Fatalf("task notice = %v, %v", found, err)
	}
	return item
}

func TestHasQueuedCompletionRetiresTheTaskNoticeOnceTheTaskRowIsGone(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-task-removed")
	w, st, run := productionPublicationCompletionClaimsFixture(t, runID)
	queued, err := w.hasQueuedCompletion(t.Context(), run, productionInvocationID(runID))
	if err != nil || queued {
		t.Fatalf("hasQueuedCompletion() = %t, %v; want false, nil", queued, err)
	}
	if notice := productionPublicationCompletionClaimsNotice(t, st, runID); notice.Status != domain.StatusSuperseded {
		t.Fatalf("task notice after the row was removed = %q, want superseded", notice.Status)
	}
}

func TestHasQueuedCompletionHoldsAnUnreadableTaskInsteadOfEndingThePass(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-task-unreadable")
	w, st, run := productionPublicationCompletionClaimsFixture(t, runID)
	productionPublicationCompletionClaimsSeedUnreadableTask(t, st, runID)
	queued, err := w.hasQueuedCompletion(t.Context(), run, productionInvocationID(runID))
	if err != nil || !queued {
		t.Fatalf("hasQueuedCompletion() = %t, %v; want true, nil", queued, err)
	}
	if notice := productionPublicationCompletionClaimsNotice(t, st, runID); notice.Status != domain.StatusOpen {
		t.Fatalf("task notice over an unreadable row = %q, want open", notice.Status)
	}
}

func TestAuthenticatesTerminalReadsOnlyAnAbsentTaskRowAsARepair(t *testing.T) {
	t.Parallel()
	for name, seedRow := range map[string]bool{"task row present": true, "task row removed": false} {
		runID := domain.RunID("run-terminal-lookup")
		w, st, run := productionPublicationCompletionClaimsFixture(t, runID)
		if seedRow {
			productionPublicationCompletionClaimsSeedUnreadableTask(t, st, runID)
		}
		terminal := productionTerminalRecord{InvocationID: productionInvocationID(runID), RunID: runID}
		authenticated, err := w.authenticatesTerminal(t.Context(), run, terminal)
		if err != nil || authenticated {
			t.Fatalf("%s: authenticatesTerminal() = %t, %v; want false, nil", name, authenticated, err)
		}
		want := domain.StatusSuperseded
		if seedRow {
			want = domain.StatusOpen
		}
		if notice := productionPublicationCompletionClaimsNotice(t, st, runID); notice.Status != want {
			t.Fatalf("%s: task notice with no admission record = %q, want %q", name, notice.Status, want)
		}
	}
}

func TestHasQueuedCompletionRetiresTheTaskNoticeOnAReadableTask(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-task-readable")
	w, st, run := productionPublicationCompletionClaimsFixture(t, runID)
	task := validPublicationTask(t, runID, run.ProjectID)
	payload, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(t.Context(), task.intentKey(), KindProductionPublicationRequested, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	queued, err := w.hasQueuedCompletion(t.Context(), run, task.ProducingInvocationID)
	if err != nil || !queued {
		t.Fatalf("hasQueuedCompletion() = %t, %v; want true, nil", queued, err)
	}
	if notice := productionPublicationCompletionClaimsNotice(t, st, runID); notice.Status != domain.StatusSuperseded {
		t.Fatalf("task notice over a readable task = %q, want superseded", notice.Status)
	}
}

func TestProductionPublicationCompletionLeavesAnInPlaceCycleWithoutAReadyItemIncomplete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	payload, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, task.intentKey(), KindProductionPublicationRequested, payload); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(ctx, task.intentKey())
	}); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: task.RunID, ProjectID: task.ProjectID}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, task.intentKey())
		if err != nil {
			return err
		}
		identity, complete, err := productionPublicationCompletion(ctx, tx, run, entry, nil, false)
		if err != nil || complete {
			t.Fatalf("completion = %+v, %t, %v; want an incomplete cycle", identity, complete, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
