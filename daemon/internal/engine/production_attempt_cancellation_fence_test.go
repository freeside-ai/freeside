package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAReplayedAllocationKeepsTheCancellationFence(t *testing.T) {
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
	if made, err := ReattemptProductionRun(t.Context(), f.store, retry); err != nil || !made.Created {
		t.Fatalf("first retry = created %t, %v", made.Created, err)
	}
	stopRunTask(t, f.store, f.run.ID)
	if _, err := ReattemptProductionRun(t.Context(), f.store, retry); !errors.Is(err, store.ErrTaskCancellationFenced) {
		t.Fatalf("replay of the allocated retry on a stopped task = %v, want ErrTaskCancellationFenced", err)
	}
}
