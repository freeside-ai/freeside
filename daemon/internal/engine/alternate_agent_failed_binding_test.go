package engine

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAFailureWithNoAgentBindingOffersNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	taskID := f.task(t, f.run.ID).ID
	unadmitted := alternateAgentFailure{
		taskID: taskID, role: domain.RoleImplementer, cause: domain.FailureCauseQuota, invocationID: "inv-never-admitted",
	}
	if got := f.offers(t, unadmitted); got != nil {
		t.Errorf("offers for an invocation with no admission = %+v, want none", got)
	}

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
			Status: domain.ExecutionOutcomeFailed, Summary: "provider refused",
			Cause: domain.FailureCauseQuota, RecordedAt: agentTestAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	unbound := unadmitted
	unbound.invocationID = admission.InvocationID
	if got := f.offers(t, unbound); got != nil {
		t.Errorf("offers for an admission that binds no agent = %+v, want none", got)
	}
}
