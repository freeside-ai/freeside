package integration_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestCardAdmissionRefusesACardTheRetryAttemptDoesNotCite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	main := newAlternateAgentIdentity("claude-main", "acct-alternate-0001")
	second := newAlternateAgentIdentity("claude-second", "acct-alternate-0002")
	f, selection := openAlternateAgentFixture(t, main, second)
	failure := driveImplementationFailure(t, f, capabilityRetryManifest(t), fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result: exec.StageResult{
			Summary: "The provider refused the agent's credential.", Cause: domain.FailureCauseCredentialExpired,
		},
	})
	operator := signet.NewService(f.store, signet.WithBlobStore(f.blobs),
		signet.WithClock(func() time.Time { return admittedAt.Add(time.Minute) }),
		signet.WithAlternateAgentRetrier(selection.AcceptAlternateAgentRetryTx))
	if _, err := operator.Submit(ctx, signet.ClientCommand{
		CommandID: alternateRetryCommandID, DeviceID: deviceA, ExpectedEntityVersion: failure.card.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: failure.card.Item.ID, Action: domain.ActionRetryWithAlternateAgent,
			ItemVersion:          failure.card.Item.ItemVersion,
			AlternateAgentChoice: &signet.AlternateAgentChoice{EnrollmentID: second.enrollment.ID},
		},
	}); err != nil {
		t.Fatalf("submit retry_with_alternate_agent: %v", err)
	}
	var record domain.AlternateAgentRetry
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetAlternateAgentRetryByCommand(ctx, alternateRetryCommandID)
		return err
	}); err != nil {
		t.Fatalf("read the operator's record: %v", err)
	}
	other := record
	other.CommandID = "command-uncited-card"
	other, err := domain.NewAlternateAgentRetry(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAlternateAgentRetry(ctx, other)
	}); err != nil {
		t.Fatalf("store a second card record: %v", err)
	}

	retryInvocation := productionInvocationForRun(failure.retryRunID)
	f.driver.Script(retryInvocation, fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result:  exec.StageResult{Summary: "The retry ran under the chosen agent."},
	})
	reconcileCapabilityRetryPass(t, f, "alternate agent retry")

	var admission domain.ExecutionAdmission
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, retryInvocation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if admission.AgentBinding == nil || admission.AgentBinding.SelectionRecordID != record.ID {
		t.Fatalf("retry admission binds %+v, want card %s", admission.AgentBinding, record.ID)
	}
	binding := *admission.AgentBinding
	binding.SelectionRecordID = other.ID
	admission.AgentBinding = &binding
	if admission.ID, err = admission.ComputeID(); err != nil {
		t.Fatal(err)
	}
	err = f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionAdmission(ctx, admission)
	})
	if !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
		t.Fatalf("admission citing card %s while its attempt cites %s = %v, want ErrAdmissionDerivationMismatch",
			other.ID, record.ID, err)
	}
}
