package engine

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRetryCommandResolvedNeedsTheCardAndVersionItDecided(t *testing.T) {
	t.Parallel()
	decidedAt := time.Unix(100, 0).UTC()
	card := domain.AttentionItem{
		ID: "item-execution_failure-inv-spec-2", Type: domain.AttentionExecutionFailure,
		RequestedDecision: []domain.Action{domain.ActionRetry, domain.ActionDiscuss, domain.ActionStop},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeLost, Stage: domain.StageNameSpecification,
			InvocationID: "inv-spec-2", RetryOutlook: domain.RetryOutlookMaySucceed,
		},
		ItemVersion: 2, Status: domain.StatusResolved, DecidedAt: &decidedAt,
		Conclusion: &domain.Conclusion{
			Cause:    domain.ConcludedByDecision,
			Decision: &domain.ConclusionDecision{CommandID: "command-retry", Action: domain.ActionRetry},
		},
	}
	command := domain.Command{
		CommandID: "command-retry", ItemID: card.ID, ItemVersion: 1, Action: domain.ActionRetry,
	}
	if !retryCommandResolved(command, card) {
		t.Fatal("the accepted Retry that resolved the card was refused")
	}
	otherVersion := command
	otherVersion.ItemVersion = 0
	otherItem := command
	otherItem.ItemID = "item-execution_failure-inv-spec-3"
	for name, c := range map[string]domain.Command{"an older version": otherVersion, "another card": otherItem} {
		if retryCommandResolved(c, card) {
			t.Errorf("a command deciding %s was accepted", name)
		}
	}
}
