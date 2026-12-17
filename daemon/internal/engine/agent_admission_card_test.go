package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAgentAdmissionCardRunsItsSelectionUnderTheLineupPrompt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	card := func(selection *domain.TaskLineSelection) domain.AlternateAgentRetry {
		record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
			TaskID: failure.taskID, Role: domain.RoleImplementer, FailedInvocationID: failure.invocationID,
			ItemID: "item-card", CommandID: "cmd-card", Selection: selection, Pool: routerSecondPool,
			Qualification: domain.AlternateAgentDifferentPool, RecordedAt: agentTestAt.Add(2 * time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	resolve := func(record domain.AlternateAgentRetry) (RoleAgent, error) {
		var agent RoleAgent
		err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			agent, err = resolveCardAgent(ctx, tx, f.selection.Tree, domain.RoleImplementer, record, domain.DaemonHostID)
			return err
		})
		return agent, err
	}

	chosen := card(f.lineSelection(t, agentTestSecondAgent))
	agent, err := resolve(chosen)
	if err != nil {
		t.Fatal(err)
	}
	if agent.Line.PromptDigest != agentTestPrompts[domain.RoleImplementer].Digest {
		t.Errorf("card agent prompt = %s, want the lineup line's", agent.Line.PromptDigest)
	}
	if agent.Line.Names != chosen.Selection.Names() {
		t.Errorf("card agent names = %+v, want the record's %+v", agent.Line.Names, chosen.Selection.Names())
	}
	if source, id := agent.SelectionSource(); source != domain.AgentSelectionSourceCard || id != chosen.ID {
		t.Errorf("card agent source = %s %s, want the card %s", source, id, chosen.ID)
	}
	if got := agent.Describe(); got != "the line's selection" {
		t.Errorf("card agent Describe = %q, want the record's names hidden", got)
	}
	agent.TaskLine = &domain.TaskLine{ID: "line-under-the-card"}
	if source, _ := agent.SelectionSource(); source != domain.AgentSelectionSourceCard {
		t.Errorf("a card over a task line cites %s, want the card", source)
	}

	foreign := card(&domain.TaskLineSelection{EnrollmentID: unservedCanary, ModelID: "claude-implementer-test", Effort: "high"})
	if _, err := resolve(foreign); err == nil || strings.Contains(err.Error(), unservedCanary) {
		t.Errorf("a card on an enrollment the store lacks = %v, want a refusal without the record's text", err)
	}
}
