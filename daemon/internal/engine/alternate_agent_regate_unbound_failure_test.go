package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestACardRegateRefusesAFailedInvocationAdmittedWithNoAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	admission, admitted, err := f.admit(t)
	if err != nil || !admitted {
		t.Fatalf("admitAttempt = %t, %v", admitted, err)
	}
	admission.AgentBinding = nil
	if admission.ID, err = admission.ComputeID(); err != nil {
		t.Fatal(err)
	}
	f.record(t, admission)
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: admission.InvocationID, AdmissionID: admission.ID,
			Status: domain.ExecutionOutcomeFailed, Summary: "credential expired",
			Cause: domain.FailureCauseCredentialExpired, RecordedAt: agentTestAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: f.task(t, f.run.ID).ID, Role: domain.RoleImplementer, FailedInvocationID: admission.InvocationID,
		ItemID: "item-card", CommandID: "cmd-card", Selection: f.lineSelection(t, agentTestSecondAgent),
		Pool: routerSecondPool, Qualification: domain.AlternateAgentValidGeneration,
		RecordedAt: agentTestAt.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	err = f.store.Read(ctx, func(tx *store.ReadTx) error {
		return regateCardAgent(ctx, tx, record, f.cardRoleAgent(t, ctx, tx, agentTestSecondAgent))
	})
	if err == nil || !strings.Contains(err.Error(), "admitted with no agent to compare") {
		t.Fatalf("regate over an unbound failed admission = %v, want it refused", err)
	}
}
