package engine

import (
	"context"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func productionPublicationTaskClaimsReentry(predecessor domain.ItemID, producer domain.InvocationID) productionPublicationTask {
	return productionPublicationTask{
		RunID: "run-1", HeadSHA: "head", ProducingInvocationID: producer,
		Successor: &domain.PublicationSuccessor{
			PredecessorItemID: predecessor,
			Reentry: &domain.PublicationSuccessorReentry{
				Reason: domain.ReadinessInvalidationBaseAdvanced, BaseSHA: "base", HeadSHA: "head",
			},
		},
	}
}

func TestProductionRunIDFromPublicationTaskKeyReadsOnlyKeysThisLaneFiles(t *testing.T) {
	t.Parallel()
	if runID, ok := productionRunIDFromPublicationTaskKey(productionPublicationTaskKey("run-1")); !ok || runID != "run-1" {
		t.Fatalf("round trip = %q, %t; want run-1", runID, ok)
	}
	for _, key := range []string{productionPublicationTaskKey(""), "production-publication-reentry/run-1/x", "run-1"} {
		if runID, ok := productionRunIDFromPublicationTaskKey(key); ok {
			t.Errorf("productionRunIDFromPublicationTaskKey(%q) = %q, want no run", key, runID)
		}
	}
}

func TestReentryCheckpointKeySeparatesBaseAdvanceCyclesOnTheSameHead(t *testing.T) {
	t.Parallel()
	first := productionPublicationTaskClaimsReentry("ready-1", "")
	second := productionPublicationTaskClaimsReentry("ready-2", "")
	if first.reentryCheckpointKey() == second.reentryCheckpointKey() {
		t.Fatalf("two re-entries of head %s share checkpoint key %q", first.HeadSHA, first.reentryCheckpointKey())
	}
}

func TestVerificationCheckpointKeyUsesTheReentryKeyOnlyForAnInPlaceCycle(t *testing.T) {
	t.Parallel()
	inPlace := productionPublicationTaskClaimsReentry("ready-1", "")
	if got := inPlace.verificationCheckpointKey(); got != inPlace.reentryCheckpointKey() {
		t.Fatalf("in-place verificationCheckpointKey() = %q, want the re-entry key", got)
	}
	beforePublication := productionPublicationTaskClaimsReentry("ready-1", "invocation-1")
	if got := beforePublication.verificationCheckpointKey(); got == beforePublication.reentryCheckpointKey() {
		t.Fatalf("before-publication verificationCheckpointKey() = %q, want its ordinary candidate key", got)
	}
}

func TestBlockedMilestoneInvocationIDGivesEachReevaluationItsOwnMilestone(t *testing.T) {
	t.Parallel()
	task := productionPublicationTask{RunID: "run-1", PublicationID: "publish-1"}
	first, second := task, task
	first.reevaluation = &productionReevaluation{CommandID: "command-1"}
	second.reevaluation = &productionReevaluation{CommandID: "command-2"}
	ids := map[domain.InvocationID]bool{
		task.blockedMilestoneInvocationID():   true,
		first.blockedMilestoneInvocationID():  true,
		second.blockedMilestoneInvocationID(): true,
	}
	if len(ids) != 3 {
		t.Fatalf("blocked milestone invocations = %v, want one per reevaluation and the publication's own", ids)
	}
}

func TestWaitingReevaluationRunWaitsOnlyForAReevaluationIntent(t *testing.T) {
	t.Parallel()
	pending := fmt.Errorf("reconstruct: %w", errReevaluationPredecessorPending)
	intent := store.QueueEntry{
		Kind:           signet.PublicationReevaluationRequestedKind,
		IdempotencyKey: signet.PublicationReevaluationKey("run-1", "command-1"),
	}
	if runID, waiting := waitingReevaluationRun(intent, pending); !waiting || runID != "run-1" {
		t.Fatalf("reevaluation intent = %q, %t; want it to wait on run-1", runID, waiting)
	}
	continuation := intent
	continuation.Kind = KindProductionPublicationRequested
	if runID, waiting := waitingReevaluationRun(continuation, pending); waiting {
		t.Fatalf("an entry of another kind waits on %q", runID)
	}
}

func TestQuarantineTaskRowHoldsOnlyARunTheStoreHas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, st := newQuarantineEngine(t, ctx)
	run := productionOwnershipRun("run-task-row")
	seedProductionOwnershipRun(t, ctx, st, run)
	w := &productionPublicationWorkflow{store: st, attention: e.signet}
	if quarantined, err := w.quarantineTaskRow(ctx, "run-unknown"); err != nil || quarantined {
		t.Fatalf("quarantineTaskRow(unknown run) = %t, %v; want the caller's failure to stand", quarantined, err)
	}
	if quarantined, err := w.quarantineTaskRow(ctx, run.ID); err != nil || !quarantined {
		t.Fatalf("quarantineTaskRow(%s) = %t, %v; want it held", run.ID, quarantined, err)
	}
	item, found, err := readProductionQuarantineItem(ctx, st,
		productionQuarantineOccurrenceID(productionTaskQuarantinePrefix, run.ID, 1))
	if err != nil || !found || item.ProjectID != run.ProjectID || item.Status != domain.StatusOpen {
		t.Fatalf("task notice = %#v, %t, %v; want an open notice in project %s", item, found, err, run.ProjectID)
	}
}
