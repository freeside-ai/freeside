package engine

import (
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (f *agentAdmissionFixture) alternateAgentSelectionNaming(
	t *testing.T, enrollment domain.ClientEnrollment,
) AgentSelection {
	t.Helper()
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: enrollment, Writers: agentTestWriters(), TermsBasisDate: "2026-08-01",
		Prompts: agentTestPrompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	selection := f.selection
	if selection.Tree, err = agenttree.Parse(files); err != nil {
		t.Fatal(err)
	}
	if selection.LineupRevision, err = agenttree.Revision(files); err != nil {
		t.Fatal(err)
	}
	return selection
}

func TestALineupEnrollmentTheStoreLacksOffersOnlyCataloguedAgents(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	gone := f.enrollment
	gone.ID = "claude-gone/claude_code"
	f.selection = f.alternateAgentSelectionNaming(t, gone)
	if got := f.offers(t, failure); got != nil {
		t.Fatalf("offers with no catalog and no lineup client = %+v, want none", got)
	}
	f.recordCatalog(t, second.ID, "claude-implementer-test", "low", "high")
	want := []domain.AlternateAgentOffer{{
		Enrollment: second.ID, Pool: routerSecondPool, Harness: domain.HarnessClientClaudeCode,
		Model: "claude-implementer-test", Qualification: domain.AlternateAgentDifferentPool,
	}}
	if got := f.offers(t, failure); !reflect.DeepEqual(got, want) {
		t.Fatalf("offers with a catalogued enrollment = %+v, want %+v", got, want)
	}
}
