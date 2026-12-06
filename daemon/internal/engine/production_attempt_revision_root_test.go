package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func productionAttemptRevisionRootApprovedImplementation(t *testing.T) (blockedImplementationFixture, domain.RunID, domain.RunID) {
	t.Helper()
	f := newBlockedImplementationCampaignFixture(t, domain.BlockedKindOwnerDecision, decisionsFixture()[0].Question)
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	f.assertQuestion(t)
	snapshot, err := f.signet.GetAttentionItem(t.Context(), f.questionID())
	if err != nil {
		t.Fatal(err)
	}
	route := domain.AnswerRouteReviseSpecification
	const commandID = "answer-revise-root"
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: f.questionID(), Action: domain.ActionAnswerAndRetry,
			ItemVersion: snapshot.Item.ItemVersion, ArtifactDigests: snapshot.Item.ArtifactDigests,
			Message: "Narrow the scope to the current adapter only.", AnswerRoute: &route,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if created, err := f.engine.reconcileOperatorFeedback(t.Context()); err != nil || created != 1 {
		t.Fatalf("reconcileOperatorFeedback = %d, %v", created, err)
	}
	implementationRunID := derivedRevisionImplementationRunID(commandID)
	specificationRunID, err := SpecificationRunIDForImplementation(implementationRunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := specifyfake.Script(f.driver, specificationInvocationID(specificationRunID, 2), 0, 0,
		specify.Output{Specification: &specify.Specification{
			Summary: "The revised plan is ready.", Body: "# Specification\n\nImplement the narrowed workflow.",
			Addressals: []specify.Addressal{{CommentID: commandID, Response: "Narrowed the scope per the answer."}},
		}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatalf("revision specification reconcile: %v", err)
	}
	productionAttemptRevisionRootFailImplementation(t, f, implementationRunID)
	return f, specificationRunID, implementationRunID
}

func productionAttemptRevisionRootFailImplementation(
	t *testing.T, f blockedImplementationFixture, implementationRunID domain.RunID,
) {
	t.Helper()
	ctx := t.Context()
	invocationID := productionInvocationID(implementationRunID)
	f.driver.Script(invocationID, execfake.StageScript{
		Outcome: execfake.OutcomeFail, Result: exec.StageResult{Summary: "The revised implementation failed."},
	})
	var entry store.QueueEntry
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(ctx, string(invocationID))
		return err
	}); err != nil {
		t.Fatalf("the approved revision has no implementation: %v", err)
	}
	request, err := decodeProductionRequest(entry)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := f.engine.loadProductionBinding(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	stage, ok := findProductionStage(binding.run)
	if !ok {
		t.Fatal("the revised implementation has no production stage")
	}
	admission, base, admitted, err := f.engine.admitAttempt(ctx, binding, stage, invocationID)
	if err != nil || !admitted {
		t.Fatalf("admit the revised implementation = admitted %t, %v", admitted, err)
	}
	_, effective, bound, err := f.engine.recordAttempt(
		ctx, binding.run.ID, stage.ID, invocationID, binding.purpose, entry.Status,
		new(store.OfferAdmission(admission)), base,
	)
	if err != nil || !bound {
		t.Fatalf("record the revised implementation's attempt = bound %t, %v", bound, err)
	}
	if err := f.driver.Start(ctx, invocationID, exec.StartSpecFromAdmission(effective)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.MarkOutboxDispatched(ctx, string(invocationID)); err != nil {
			return err
		}
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: binding.run.ID, Kind: domain.MilestoneInvocationStarted,
			InvocationID: &invocationID, RecordedAt: f.now.UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("collect the revised implementation's failure: %v", err)
	}
}

func TestReattemptOfARevisionCampaignBindsItsSpecificationRootAtIterationTwo(t *testing.T) {
	t.Parallel()
	f, specificationRunID, implementationRunID := productionAttemptRevisionRootApprovedImplementation(t)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetOutbox(t.Context(), string(specificationInvocationID(specificationRunID, 1)))
		if err == nil {
			t.Fatalf("revision specification run %s has an iteration-1 marker", specificationRunID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	retry, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
		ParentRunID: implementationRunID, Reason: "try again",
	})
	if err != nil {
		t.Fatalf("reattempt of the revision campaign's implementation: %v", err)
	}
	if !retry.Created || retry.Attempt.AttemptNumber != 2 || retry.Attempt.ParentRunID != implementationRunID ||
		retry.Attempt.SpecificationRunID != specificationRunID {
		t.Fatalf("reattempt = %+v, want attempt 2 of %s under %s", retry.Attempt, implementationRunID, specificationRunID)
	}
}
