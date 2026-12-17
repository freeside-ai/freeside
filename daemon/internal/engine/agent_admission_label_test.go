package engine

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAgentAdmissionLabelHidesALinesNamesUntilACatalogMatches(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.submitLineSelection(t, domain.RoleImplementer, &domain.TaskLineSelection{
		EnrollmentID: agentTestEnrollment, ModelID: unservedCatalogModel, Effort: "high",
	})
	resolve := func() RoleAgent {
		t.Helper()
		var agent RoleAgent
		if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
			var err error
			agent, err = resolveAttemptRole(
				context.Background(), tx, f.selection.Tree, f.run.ID, domain.RoleImplementer, domain.DaemonHostID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return agent
	}
	bridged := resolve()
	if bridged.Selection != (domain.AgentSelection{}) || bridged.Adapter.AdapterBuild != "" {
		t.Fatalf("resolved agent has selection %+v and adapter %q before Select", bridged.Selection, bridged.Adapter.AdapterBuild)
	}
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	selected, err := bridged.Select(adapter)
	if err != nil {
		t.Fatal(err)
	}
	if got := selected.Describe(); got != "the line's selection" {
		t.Errorf("Describe without a catalog = %q, want the line hidden", got)
	}

	f.recordCatalog(t, f.enrollment.ID, unservedCatalogModel, "low", "high")
	cataloged := resolve()
	if got := cataloged.Describe(); got != "the line's selection" {
		t.Errorf("Describe before Select = %q, want the line hidden", got)
	}
	selected, err = cataloged.Select(adapter)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := selected.Describe(), selected.Line.TaskLineSelection().Text(); got != want {
		t.Errorf("Describe after a catalog match = %q, want %q", got, want)
	}
}
