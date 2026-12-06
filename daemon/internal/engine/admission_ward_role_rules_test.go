package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestALineupAdmitterRefusesAStageNoWardRoleRunsBeforeAnyAgentCheck(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.engine.admission.environment.Agents.Gate = func(context.Context) error {
		return errors.New("admission_ward_role_rules gate refusal")
	}
	stage := f.stage
	stage.Name = "review"
	_, _, admitted, err := f.engine.admitAttempt(t.Context(), f.binding, stage, f.binding.invocation.ID)
	var refusal *AgentAdmissionRefusal
	if admitted || !errors.As(err, &refusal) || refusal.Refusal.Check != domain.AdmissionCheckAgentRole ||
		!errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("admit a stage no role runs = admitted %t, %v; want the agent-role refusal", admitted, err)
	}
}
