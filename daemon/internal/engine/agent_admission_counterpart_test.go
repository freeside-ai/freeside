package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAgentAdmissionEscalatedLinePrintsOnlyTheLineupCounterpart(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, selection *domain.TaskLineSelection) *agentAdmissionFixture {
		f := newAgentAdmissionFixture(t)
		f.addEscalatedSpecifier(t, true)
		task := f.task(t, f.run.ID)
		f.recordTriage(t, domain.TaskTriage{
			TaskID: task.ID, Outcome: domain.TriageOutcomeBudgetSpent, Escalated: true, RecordedAt: agentTestAt,
		})
		if selection != nil {
			f.appendLine(t, domain.TaskLineInput{
				TaskID: task.ID, Role: domain.RoleSpecifier, Selection: selection,
				Source: domain.TaskLineSourceTriage, SetBy: string(task.ID),
			}, agentTestAt)
		}
		return f
	}
	t.Run("a line that is not the counterpart", func(t *testing.T) {
		t.Parallel()
		f := setup(t, &domain.TaskLineSelection{EnrollmentID: agentTestEnrollment, ModelID: unservedCanary, Effort: "high"})
		counterpart := f.lineSelection(t, agentTestEscalatedAgent).Text()
		_, err := f.admitRole(t, domain.RoleSpecifier)
		if !errors.Is(err, ErrAgentNotAdmissible) || !strings.Contains(err.Error(), "it selects other than "+counterpart) ||
			strings.Contains(err.Error(), unservedCanary) {
			t.Fatalf("admission = %v, want a refusal naming %s and not the line's text", err, counterpart)
		}
	})
	t.Run("the counterpart refused after resolution", func(t *testing.T) {
		t.Parallel()
		f := setup(t, nil)
		counterpart := f.lineSelection(t, agentTestEscalatedAgent).Text()
		f.appendLine(t, domain.TaskLineInput{
			TaskID: f.task(t, f.run.ID).ID, Role: domain.RoleSpecifier, Selection: f.lineSelection(t, agentTestEscalatedAgent),
			Source: domain.TaskLineSourceTriage, SetBy: string(f.task(t, f.run.ID).ID),
		}, agentTestAt)
		f.selection.EffectiveEgress = []string{"example.com:443"}
		_, err := f.admitRole(t, domain.RoleSpecifier)
		detail := admissionRefusalDetail(err)
		if detail == nil || detail.Check != domain.AdmissionCheckAgentEgressAuthority ||
			detail.Agent == nil || *detail.Agent != counterpart {
			t.Fatalf("hold detail = %s, want the egress check naming %s", renderDetail(detail), counterpart)
		}
	})
}
