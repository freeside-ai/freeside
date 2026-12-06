package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAgentAdmissionRoleHarnessClientIgnoresTheIntegrityMark(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.markCurrentGeneration(t, f.enrollment.ID)
	client, err := RoleHarnessClient(context.Background(), f.store, f.selection.Tree, domain.RoleImplementer)
	if err != nil || client != f.enrollment.HarnessClient {
		t.Fatalf("RoleHarnessClient = %s, %v; want %s on a marked generation", client, err, f.enrollment.HarnessClient)
	}
	if _, err := ResolveRole(context.Background(), f.store, f.selection.Tree, domain.RoleImplementer); !errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		t.Fatalf("ResolveRole = %v, want the integrity mark", err)
	}
}

func TestAgentAdmissionTaskLineOnAMarkedGenerationRefusesWithTheMark(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	f.submitLine(t, domain.RoleImplementer, agentTestSecondAgent)
	f.markCurrentGeneration(t, second.ID)
	_, admitted, err := f.admit(t)
	if admitted || !errors.Is(err, domain.ErrGenerationIntegrityMarked) {
		t.Fatalf("admitAttempt = %t, %v; want the integrity mark", admitted, err)
	}
	if detail := admissionRefusalDetail(err); detail == nil || detail.Check != domain.AdmissionCheckGenerationIntegrityMarked {
		t.Fatalf("hold detail = %s, want the credential integrity check", renderDetail(detail))
	}
}
