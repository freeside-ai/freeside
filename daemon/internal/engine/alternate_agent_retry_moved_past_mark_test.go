package engine

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAMoveOverAHoldWithNoQuotaWindowNamesNothingItPassedOver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	policy := f.setRoutingPolicy(t, agentTestAt,
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
	heldAt := agentTestAt.Add(time.Minute)
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordRunHold(ctx, domain.RunHoldObservation{
			RunID: f.run.ID, Reason: domain.HoldAttendedModeActive,
			FirstObservedAt: heldAt, LastObservedAt: heldAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	var mark *domain.TaskLinePassedOverMark
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		mark, err = f.selection.movedPastMark(ctx, tx, policy, f.run.ID, failure.invocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if mark != nil {
		t.Fatalf("a hold with no quota window named %+v", mark)
	}
}
