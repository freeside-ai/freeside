package engine

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestProductionFailureItemPutsTheAlternateAgentFirst(t *testing.T) {
	t.Parallel()
	role := domain.RoleImplementer
	facts := &domain.ExecutionFailureFacts{
		Outcome: domain.ExecutionOutcomeFailed, Stage: domain.StageNameImplementation,
		InvocationID: "inv-implement", RetryOutlook: domain.RetryOutlookMaySucceed,
		Cause: domain.FailureCauseQuota,
		Admitted: &domain.InvocationAdmissionFacts{
			InvocationID: "inv-implement", Kind: domain.AdmissionKindExecution, Role: &role,
			AdmittedAt: time.Unix(0, 0).UTC(),
		},
	}
	terminal := productionTerminalRecord{
		InvocationID: "inv-implement", RunID: "run-1", Status: exec.StatusFailed,
	}
	run := domain.Run{ID: "run-1", ProjectID: "project-1"}
	offers := []domain.AlternateAgentOffer{{
		Enrollment: "anthropic-b/claude_code", Pool: "identity:anthropic-b",
		Harness: domain.HarnessClientClaudeCode, Model: "claude-opus-5-5",
		Qualification: domain.AlternateAgentDifferentPool,
	}}
	item, err := productionFailureItem(run, terminal, time.Unix(0, 0).UTC(), facts, offers, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(item.RequestedDecision) == 0 || item.RequestedDecision[0] != domain.ActionRetryWithAlternateAgent {
		t.Fatalf("actions = %v, want the alternate-agent retry first", item.RequestedDecision)
	}
	without, err := productionFailureItem(run, terminal, time.Unix(0, 0).UTC(), facts, nil, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if without.Offers(domain.ActionRetryWithAlternateAgent) {
		t.Fatalf("actions without offers = %v, want no alternate-agent retry", without.RequestedDecision)
	}
}
