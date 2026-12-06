package engine

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAgentAdmissionPassedOverMarkWithoutAnEnrollmentOrdersNothing(t *testing.T) {
	t.Parallel()
	policy := domain.RoutingPolicy{Roles: []domain.RoutingPolicyRole{
		order(domain.RoleImplementer, agentTestEnrollment),
	}}
	cases := []struct {
		name string
		mark *domain.TaskLinePassedOverMark
		want bool
	}{
		{name: "no mark", mark: nil, want: true},
		{name: "an ordered enrollment", mark: &domain.TaskLinePassedOverMark{Enrollment: agentTestEnrollment}, want: true},
		{name: "an unordered enrollment", mark: &domain.TaskLinePassedOverMark{Enrollment: agentTestSecondEnrollment}, want: false},
		{name: "a pre-enrollment agent mark", mark: &domain.TaskLinePassedOverMark{Agent: agentTestWriterAgent}, want: false},
	}
	for _, tc := range cases {
		if got := policyOrdersPassedOver(policy, tc.mark); got != tc.want {
			t.Errorf("%s: policyOrdersPassedOver = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestAgentAdmissionEscalatedRouterLineMayCiteAnUnorderedPassedOver(t *testing.T) {
	t.Parallel()
	f, policy, second := escalatedRoutingFixture(t)
	f.escalate(t)
	provenance := policyOrder(policy.Revision, routerSecondPool)
	provenance.PassedOver = &domain.TaskLinePassedOverMark{
		Enrollment: "claude-unordered/claude_code", Pool: routerMainPool, Window: "five_hour",
		Source: domain.ExhaustedMarkProviderRefusal, MarkedAt: agentTestAt.Add(-time.Minute),
	}
	task := f.task(t, f.run.ID)
	f.appendLine(t, domain.TaskLineInput{
		TaskID: task.ID, Role: domain.RoleImplementer, Selection: f.lineSelection(t, agentTestSecondAgent),
		Source: domain.TaskLineSourceRouter, SetBy: routerSetBy(task.ID), Provenance: provenance,
	}, agentTestAt.Add(time.Minute))
	admission, err := f.admitRole(t, domain.RoleImplementer)
	if err != nil || admission.binding.EnrollmentID != second.ID {
		t.Fatalf("admission = %+v, %v; want the escalated task's routed line admitted", admission.binding, err)
	}
}

func TestAgentAdmissionEscalatedMoveMayCiteAnUnorderedPassedOver(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	f.addEscalatedSpecifier(t, true)
	policy := f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleSpecifier, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
	f.escalate(t)
	moved := f.moveTask(t, policy, &domain.TaskLinePassedOverMark{
		Enrollment: "claude-unordered/claude_code", Pool: routerMainPool, Window: "five_hour",
		Source: domain.ExhaustedMarkProviderRefusal, MarkedAt: agentTestAt.Add(-2 * time.Minute),
	}, false)
	if line := moved[domain.RoleImplementer]; line.Provenance == nil || line.Provenance.PassedOver == nil {
		t.Fatalf("moved implementer line = %+v, want it to cite the passed-over mark", line)
	}
	admission, err := f.admitRole(t, domain.RoleImplementer)
	if err != nil || admission.binding.EnrollmentID != second.ID {
		t.Fatalf("admission = %+v, %v; want the escalated task's moved line admitted", admission.binding, err)
	}
}
