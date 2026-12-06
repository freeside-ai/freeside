package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestCardRetryRunsTheCardsAgentOverTheTasksLineSinceTheCardIsForThisAttempt(t *testing.T) {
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
	card := failure.card
	operator := signet.NewService(f.store, signet.WithBlobStore(f.blobs),
		signet.WithClock(func() time.Time { return admittedAt.Add(time.Minute) }),
		signet.WithAlternateAgentRetrier(selection.AcceptAlternateAgentRetryTx))
	if _, err := operator.Submit(ctx, signet.ClientCommand{
		CommandID: alternateRetryCommandID, DeviceID: deviceA, ExpectedEntityVersion: card.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: card.Item.ID, Action: domain.ActionRetryWithAlternateAgent,
			ItemVersion:          card.Item.ItemVersion,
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
	onMain := alternateSelection(t, selection, main)
	changed, err := engine.ChangeTaskLine(ctx, f.store, engine.ChangeTaskLineRequest{
		TaskID: record.TaskID, Role: domain.RoleImplementer, Selection: &onMain,
		Source: domain.TaskLineSourceCLILineChange,
	}, admittedAt.Add(2*time.Minute))
	if err != nil || !changed.Recorded || changed.Line == nil {
		t.Fatalf("set the implementer's line on the main enrollment = %+v, %v", changed, err)
	}

	retryInvocation := productionInvocationForRun(failure.retryRunID)
	f.driver.Script(retryInvocation, fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result:  exec.StageResult{Summary: "The retry ran under the card's agent."},
	})
	pass := reconcileCapabilityRetryPass(t, f, "card retry over a task line")
	if pass.RunTransitions != 1 || pass.InvocationsStarted != 1 {
		t.Fatalf("card retry pass = %+v, want one transition and one start", pass)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, retryInvocation)
		if err != nil {
			return err
		}
		binding := admission.AgentBinding
		if binding == nil || binding.EnrollmentID != second.enrollment.ID ||
			binding.SelectionSource != domain.AgentSelectionSourceCard || binding.SelectionRecordID != record.ID {
			t.Errorf("retry admission binds %+v, want the card %s's %s over the line %s on %s",
				binding, record.ID, second.enrollment.ID, changed.Line.ID, main.enrollment.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
