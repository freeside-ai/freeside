package integration_test

import (
	"io"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	alternateCardRoleWriterEnrollment = domain.ClientEnrollmentID("auth-claude-writer/claude_code")
	alternateCardRoleSecondEnrollment = domain.ClientEnrollmentID("auth-claude-second/claude_code")
)

func alternateCardRoleCarriedRetry(t *testing.T) (*productionPublicationHarness, domain.AlternateAgentRetry) {
	t.Helper()
	p := newProductionPublicationHarnessWithMetadata(
		t, newPublicationHarness(t), "", nil, nil, nil, engine.ProductionPublication{}, nil, "")
	bindProductionWriters(t, p)
	alternateRoleSecondWriter(t, p)

	failed := p.invocation
	p.driver.Script(failed, fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result: exec.StageResult{
			Summary: "The provider refused the implementer's credential.", Cause: domain.FailureCauseCredentialExpired,
		},
	})
	cardID := domain.ItemID("execution-failure-" + string(failed))
	var card signet.AttentionItemSnapshot
	for pass := 0; ; pass++ {
		if pass == 6 {
			t.Fatalf("failure card %q did not open within %d passes", cardID, pass)
		}
		if _, err := p.workflow.Reconcile(p.ctx); err != nil {
			t.Fatal(err)
		}
		got, err := p.attention.GetAttentionItem(p.ctx, cardID)
		if err == nil && got.Item.Status == domain.StatusOpen {
			card = got
			break
		}
	}
	if !card.Item.Offers(domain.ActionRetryWithAlternateAgent) || len(card.Item.AlternateAgents) != 1 ||
		card.Item.AlternateAgents[0].Enrollment != alternateCardRoleSecondEnrollment {
		t.Fatalf("failure card requests %v offering %+v, want the second enrollment",
			card.Item.RequestedDecision, card.Item.AlternateAgents)
	}
	operator := signet.NewService(p.store, signet.WithBlobStore(p.blobs),
		signet.WithClock(func() time.Time { return p.now }),
		signet.WithAlternateAgentRetrier(p.agents.AcceptAlternateAgentRetryTx))
	const commandID = "command-alternate-card-role"
	if _, err := operator.Submit(p.ctx, signet.ClientCommand{
		CommandID: commandID, DeviceID: "client-device", ExpectedEntityVersion: card.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: card.Item.ID, Action: domain.ActionRetryWithAlternateAgent, ItemVersion: card.Item.ItemVersion,
			AlternateAgentChoice: &signet.AlternateAgentChoice{EnrollmentID: alternateCardRoleSecondEnrollment},
		},
	}); err != nil {
		t.Fatalf("submit retry_with_alternate_agent: %v", err)
	}

	var (
		record   domain.AlternateAgentRetry
		parent   domain.Run
		specBody []byte
	)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		if record, err = tx.GetAlternateAgentRetryByCommand(p.ctx, commandID); err != nil {
			return err
		}
		parent, err = tx.GetRun(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reader, err := p.blobs.Open(parent.SpecDigest)
	if err != nil {
		t.Fatal(err)
	}
	specBody, err = io.ReadAll(reader)
	if closeErr := reader.Close(); err != nil || closeErr != nil {
		t.Fatalf("read approved specification: %v, %v", err, closeErr)
	}
	retryRunID, err := engine.ProductionAttemptRunID(parent.CampaignID, 2)
	if err != nil {
		t.Fatal(err)
	}
	p.runID, p.invocation = retryRunID, productionInvocationForRun(retryRunID)
	p.replay = buildProductionReplayWithFilesAt(
		t, p.publicationHarness, retryRunID, parent.SpecDigest, specBody, nil, p.invocation, fakePublicationTime,
		map[string]string{"README.md": "production change\n"}, []string{"README.md"},
	)
	p.driver.Script(p.invocation, fake.StageScript{
		PendingInspects: 1, Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{HeadSHA: p.replay.HeadSHA, Summary: "The chosen agent completed the retry."},
	})
	p.startAndRecordExport(t)
	return p, record
}

func TestRemediationInACardedRetryRunsTheLineupNotTheImplementersCard(t *testing.T) {
	t.Parallel()
	p, record := alternateCardRoleCarriedRetry(t)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		attempt, err := tx.GetProductionAttemptByRun(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if attempt.AlternateAgentRetryID == nil || *attempt.AlternateAgentRetryID != record.ID {
			t.Fatalf("retry attempt cites %v, want record %s", attempt.AlternateAgentRetryID, record.ID)
		}
		admission, err := tx.GetExecutionAdmissionRecord(p.ctx, p.invocation)
		if err != nil {
			return err
		}
		if binding := admission.AgentBinding; binding == nil ||
			binding.SelectionSource != domain.AgentSelectionSourceCard ||
			binding.EnrollmentID != alternateCardRoleSecondEnrollment {
			t.Fatalf("retry implementer binding = %+v, want the card's selection on %s",
				binding, alternateCardRoleSecondEnrollment)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	p.advanceBaseBeforePublication(t, "README.md", "conflicting upstream change\n")
	r := p.startHandoffConflictRemediation(t, 1)
	binding := r.admission.AgentBinding
	if binding == nil || binding.SelectionSource == domain.AgentSelectionSourceCard ||
		binding.SelectionRecordID == record.ID || binding.EnrollmentID != alternateCardRoleWriterEnrollment {
		t.Fatalf("remediator binding = %+v, want the lineup's selection on %s, not card %s",
			binding, alternateCardRoleWriterEnrollment, record.ID)
	}
}
