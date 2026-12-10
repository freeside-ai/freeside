package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAgentAdmissionUngeneratedLineEnrollmentNamesNoPart(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.addUngeneratedEnrollment(t, "claude-bare")
	selection := *f.lineSelection(t, agentTestWriterAgent)
	selection.EnrollmentID = "claude-bare/claude_code"
	f.submitLineSelection(t, domain.RoleImplementer, &selection)
	_, admitted, err := f.admit(t)
	if admitted || !errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("admitAttempt = %t, %v; want a refusal", admitted, err)
	}
	if detail := admissionRefusalDetail(err); detail == nil || detail.Unserved != nil {
		t.Fatalf("hold detail = %s, want a refusal naming no unserved part", renderDetail(detail))
	}
}

func TestAgentAdmissionRefusesAnEnrollmentOnARouteTheTreeLacks(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.selection.Tree.Routes = slices.DeleteFunc(slices.Clone(f.selection.Tree.Routes),
		func(r agenttree.Route) bool { return r.Name == f.enrollment.Route })
	_, err := resolveAgentAdmission(context.Background(), f.store, f.selection, f.run.ID, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff,
		agentTestPrompts[domain.RoleImplementer].Digest, agentTestAt)
	if !errors.Is(err, domain.ErrAgentJoinInvalid) || !strings.Contains(err.Error(), "which the tree lacks") {
		t.Fatalf("resolveAgentAdmission = %v, want the missing route refused", err)
	}
}
