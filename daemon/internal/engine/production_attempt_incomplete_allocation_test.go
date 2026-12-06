package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const productionAttemptLegacyReason = "Retry after the provider outage."

func newProductionAttemptLegacyFixture(t *testing.T) failedImplementationFixture {
	t.Helper()
	f := newFailedImplementationCampaignFixtureScript(t, execfake.StageScript{
		Outcome: execfake.OutcomeFail,
		Result:  exec.StageResult{Summary: "the implementation failed"},
	})
	f.collect(t, f.run, f.attempt)
	return f
}

func (f failedImplementationFixture) putLegacyAllocation(t *testing.T, reason string) domain.ProductionAttempt {
	t.Helper()
	return f.putLegacyAllocationWith(t, reason, func(*domain.ProductionAttempt) {})
}

func (f failedImplementationFixture) putLegacyAllocationWith(
	t *testing.T, reason string, bind func(*domain.ProductionAttempt),
) domain.ProductionAttempt {
	t.Helper()
	ctx := t.Context()
	runID, err := ProductionAttemptRunID(f.run.CampaignID, 2)
	if err != nil {
		t.Fatal(err)
	}
	var allocation domain.ProductionAttempt
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		first, err := tx.GetProductionAttemptByRun(ctx, f.run.ID)
		if err != nil {
			return err
		}
		allocation = domain.ProductionAttempt{
			CampaignID: first.CampaignID, AttemptNumber: 2, Kind: domain.ProductionAttemptRetry,
			Reason: reason, ParentRunID: f.run.ID, SourceDigest: first.SourceDigest,
			PublicationDigest: first.PublicationDigest, ApprovedSpecDigest: f.run.SpecDigest,
			SpecificationRunID: first.SpecificationRunID, ImplementationRunID: runID,
		}
		bind(&allocation)
		return tx.PutProductionAttempt(ctx, allocation)
	}); err != nil {
		t.Fatal(err)
	}
	return allocation
}

func TestAnIncompleteAllocationIsRecoveredOnlyForTheSameIntent(t *testing.T) {
	t.Parallel()
	f := newProductionAttemptLegacyFixture(t)
	allocation := f.putLegacyAllocation(t, productionAttemptLegacyReason)

	for name, spec := range map[string]ProductionReattemptSpec{
		"another reason": {ParentRunID: f.run.ID, Reason: "A different retry."},
		"another parent": {ParentRunID: allocation.ImplementationRunID, Reason: productionAttemptLegacyReason},
	} {
		before := f.revision(t)
		if _, err := ReattemptProductionRun(t.Context(), f.store, spec); !errors.Is(err, domain.ErrImmutableTransition) {
			t.Errorf("%s: reattempt over the incomplete allocation = %v, want ErrImmutableTransition", name, err)
		}
		if after := f.revision(t); after != before {
			t.Errorf("%s: a refused reattempt moved the store revision from %d to %d", name, before, after)
		}
	}

	resumed, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
		ParentRunID: f.run.ID, Reason: productionAttemptLegacyReason,
	})
	if err != nil {
		t.Fatalf("reattempt with the allocation's own intent = %v", err)
	}
	if !resumed.Created || resumed.Attempt.AttemptNumber != 2 ||
		resumed.Run.Run.ID != allocation.ImplementationRunID {
		t.Fatalf("resumed = attempt %d run %s created %t, want the allocation's run %s",
			resumed.Attempt.AttemptNumber, resumed.Run.Run.ID, resumed.Created, allocation.ImplementationRunID)
	}
	if _, found := f.attemptRun(t, 3); found {
		t.Fatal("the recovered allocation also allocated attempt 3")
	}

	next, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
		ParentRunID: f.run.ID, Reason: productionAttemptLegacyReason,
	})
	if err == nil && next.Attempt.AttemptNumber == 2 {
		t.Fatal("an allocation whose run exists was recovered again")
	}
}

func TestAnIncompleteOperatorAllocationIsNotRecoveredByAPlainRetry(t *testing.T) {
	t.Parallel()
	f := newProductionAttemptLegacyFixture(t)
	card, snapshot := f.item(t, f.failureItemID())
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: "retry-implementation", DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{ItemID: card.ID, Action: domain.ActionRetry, ItemVersion: card.ItemVersion},
	}); err != nil {
		t.Fatal(err)
	}
	reason := "operator retry retry-implementation"
	allocation := f.putLegacyAllocationWith(t, reason, func(attempt *domain.ProductionAttempt) {
		command, invocation := "retry-implementation", f.attempt.InvocationID
		attempt.OperatorCommandID, attempt.RetryOfInvocationID = &command, &invocation
	})
	before := f.revision(t)
	if _, err := ReattemptProductionRun(t.Context(), f.store, ProductionReattemptSpec{
		ParentRunID: f.run.ID, Reason: reason,
	}); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("plain reattempt over a command's allocation = %v, want ErrImmutableTransition", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("a refused reattempt moved the store revision from %d to %d", before, after)
	}
	if f.runExists(t, allocation.ImplementationRunID) {
		t.Fatal("a plain reattempt derived the command's run")
	}
}
