package integration_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestPlainRetryAttemptRefusesTheCardsStopDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openWideCapabilityRetryFixture(t, t.TempDir(), true)
	failure := driveImplementationFailure(t, f, capabilityRetryManifest(t), fake.StageScript{
		Outcome: fake.OutcomeCrashBeforeResult,
	})
	if !failure.card.Item.Offers(domain.ActionRetry) || !failure.card.Item.Offers(domain.ActionStop) {
		t.Fatalf("card offers %v, want retry and stop", failure.card.Item.RequestedDecision)
	}
	const stopCommandID = "command-failure-stop"
	if _, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: stopCommandID, DeviceID: deviceA,
		ExpectedEntityVersion: failure.card.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: failure.card.Item.ID, Action: domain.ActionStop, ItemVersion: failure.card.Item.ItemVersion,
		},
	}); err != nil {
		t.Fatalf("submit stop: %v", err)
	}
	_, err := engine.ReattemptProductionRun(ctx, f.store, engine.ProductionReattemptSpec{
		ParentRunID: capabilityRetryRunID, Reason: "operator retry " + stopCommandID,
		OperatorCommandID: stopCommandID, RetryOfInvocationID: failure.invocation,
	})
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("reattempt bound to the card's stop decision = %v, want ErrParentKeyMismatch", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		latest, err := tx.LatestProductionAttempt(ctx, failure.campaignID)
		if err == nil && latest.AttemptNumber != 1 {
			t.Errorf("a stop decision allocated attempt %d", latest.AttemptNumber)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
