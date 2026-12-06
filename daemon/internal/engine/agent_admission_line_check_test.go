package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAgentAdmissionTaskLineCheckRunsOnlyResolution(t *testing.T) {
	t.Parallel()
	check := func(f *agentAdmissionFixture, role domain.RoleName, selection domain.TaskLineSelection) error {
		return CheckTaskLineSelection(context.Background(), f.store, f.selection.Tree, agentbaseline.RoleLaunch, role, selection)
	}
	t.Run("a marked generation", func(t *testing.T) {
		t.Parallel()
		f := newAgentAdmissionFixture(t)
		f.markCurrentGeneration(t, f.enrollment.ID)
		if err := check(f, domain.RoleImplementer, *f.lineSelection(t, agentTestWriterAgent)); err != nil {
			t.Fatalf("CheckTaskLineSelection = %v, want a pass", err)
		}
	})
	t.Run("an enrollment with no generation", func(t *testing.T) {
		t.Parallel()
		f := newAgentAdmissionFixture(t)
		f.addUngeneratedEnrollment(t, "claude-bare")
		selection := *f.lineSelection(t, agentTestWriterAgent)
		selection.EnrollmentID = "claude-bare/claude_code"
		if err := check(f, domain.RoleImplementer, selection); err != nil {
			t.Fatalf("CheckTaskLineSelection = %v, want a pass", err)
		}
	})
	t.Run("a model the catalog does not serve", func(t *testing.T) {
		t.Parallel()
		f := newAgentAdmissionFixture(t)
		f.recordCatalog(t, f.enrollment.ID, unservedCatalogModel, "low", "high")
		err := check(f, domain.RoleImplementer, domain.TaskLineSelection{
			EnrollmentID: agentTestEnrollment, ModelID: unservedCanary, Effort: "high",
		})
		if !errors.Is(err, domain.ErrDiscoveredModelUnserved) || strings.Contains(err.Error(), unservedCanary) {
			t.Fatalf("CheckTaskLineSelection = %v, want the unserved sentinel without the line's text", err)
		}
	})
	t.Run("a reviewer under the review launch shape", func(t *testing.T) {
		t.Parallel()
		f := newAgentAdmissionFixture(t)
		f.reviewTree(t)
		for _, role := range []domain.RoleName{domain.RoleReviewer, domain.RoleShadowReviewer} {
			line, err := lineupLine(f.selection.Tree, role)
			if err != nil {
				t.Fatal(err)
			}
			if err := check(f, role, line.TaskLineSelection()); err != nil {
				t.Errorf("%s: CheckTaskLineSelection = %v, want a pass", role, err)
			}
		}
	})
}
