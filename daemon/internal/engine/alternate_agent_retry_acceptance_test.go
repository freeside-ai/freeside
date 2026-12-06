package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (f *agentAdmissionFixture) acceptAlternateAgentRetry(
	t *testing.T, failure alternateAgentFailure, offers []domain.AlternateAgentOffer, choice domain.AlternateAgentChoice,
) error {
	t.Helper()
	ctx := context.Background()
	runID := f.run.ID
	item := domain.AttentionItem{
		ID: "item-alternate-card", Type: domain.AttentionExecutionFailure,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: failure.cause, Stage: domain.StageNameImplementation,
			InvocationID: failure.invocationID,
		},
		AlternateAgents: offers,
	}
	command := domain.Command{
		CommandID: "cmd-alternate", ItemID: item.ID, Action: domain.ActionRetryWithAlternateAgent,
		Message: choice.Message(),
	}
	return f.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := f.selection.AcceptAlternateAgentRetryTx(ctx, tx, command, item, agentTestAt.Add(time.Minute))
		return err
	})
}

func TestAcceptingAnAlternateNeedsAnOfferThatRequalifiesAndServesTheChoice(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	offers := f.offers(t, failure)
	if len(offers) != 1 || offers[0].Enrollment != second.ID {
		t.Fatalf("offers = %+v, want the second enrollment", offers)
	}
	choice := domain.AlternateAgentChoice{EnrollmentID: second.ID}

	if err := f.acceptAlternateAgentRetry(t, failure, nil, choice); !errors.Is(err, signet.ErrAlternateAgentNotOffered) {
		t.Errorf("a choice the card does not offer = %v, want ErrAlternateAgentNotOffered", err)
	}
	unserved := choice
	unserved.ModelID = "claude-other-test"
	if err := f.acceptAlternateAgentRetry(t, failure, offers, unserved); !errors.Is(err, signet.ErrAlternateAgentSelectionUnserved) {
		t.Errorf("a model the enrollment does not serve = %v, want ErrAlternateAgentSelectionUnserved", err)
	}
	resetsAt := agentTestAt.Add(time.Hour)
	f.markPool(t, routerSecondPool, "claude-implementer-test", &resetsAt, agentTestAt)
	if err := f.acceptAlternateAgentRetry(t, failure, offers, choice); !errors.Is(err, signet.ErrAlternateAgentNotQualified) {
		t.Errorf("an offer whose pool is now held = %v, want ErrAlternateAgentNotQualified", err)
	}
}
