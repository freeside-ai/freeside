package engine

import (
	"context"
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (f *agentAdmissionFixture) alternateAgentRetryMoveLineRoles(
	t *testing.T, policy domain.RoutingPolicy,
) []domain.RoleName {
	t.Helper()
	ctx := context.Background()
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: f.task(t, f.run.ID).ID, Role: domain.RoleImplementer, FailedInvocationID: "inv-refused",
		CommandID: "cmd-move", Selection: f.lineSelection(t, agentTestSecondAgent), Pool: routerSecondPool,
		Qualification: domain.AlternateAgentDifferentPool, RecordedAt: agentTestAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	var roles []domain.RoleName
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		inputs, err := f.selection.moveLines(ctx, tx, policy, record, nil)
		for _, input := range inputs {
			roles = append(roles, input.Role)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return roles
}

func TestMoveLinesPinTheRecordsRoleThenTheOthersInThePolicysRoleOrder(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	policy := f.setRoutingPolicy(t, agentTestAt,
		order(domain.RoleSpecifier, agentTestSecondEnrollment),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleRemediator, agentTestSecondEnrollment))
	want := []domain.RoleName{domain.RoleImplementer}
	for _, role := range policy.Roles {
		if role.Role != domain.RoleImplementer {
			want = append(want, role.Role)
		}
	}
	if len(want) != 3 {
		t.Fatalf("policy roles = %+v, want the specifier and remediator besides the implementer", policy.Roles)
	}
	if got := f.alternateAgentRetryMoveLineRoles(t, policy); !reflect.DeepEqual(got, want) {
		t.Fatalf("moved roles = %v, want %v", got, want)
	}
}

func TestMoveLinesSkipARoleWhoseNewestLineAnOperatorSet(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	policy := f.setRoutingPolicy(t, agentTestAt,
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleRemediator, agentTestSecondEnrollment))
	f.submitLine(t, domain.RoleRemediator, agentTestWriterAgent)
	if got, want := f.alternateAgentRetryMoveLineRoles(t, policy), []domain.RoleName{domain.RoleImplementer}; !reflect.DeepEqual(got, want) {
		t.Fatalf("moved roles over an operator's remediator line = %v, want %v", got, want)
	}
}
