package signet

import (
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestChoiceEncoding(t *testing.T) {
	t.Parallel()
	selection := domain.TaskLineSelection{EnrollmentID: "claude-a/claude_code", ModelID: "claude-opus-test", Effort: "high"}
	for _, tc := range []struct {
		name          string
		choice        domain.TaskLineChoice
		wantAgent     *string
		wantSelection *domain.TaskLineSelection
	}{
		{"v1 name", domain.TaskLineChoice{Role: domain.RoleImplementer, Agent: "claude-old"}, new("claude-old"), nil},
		{"v2 selection", domain.TaskLineChoice{Role: domain.RoleImplementer, Selection: &selection}, nil, &selection},
		{"cleared", domain.TaskLineChoice{Role: domain.RoleImplementer}, nil, nil},
	} {
		agent, got := choiceEncoding(tc.choice)
		if !reflect.DeepEqual(agent, tc.wantAgent) || !reflect.DeepEqual(got, tc.wantSelection) {
			t.Errorf("%s: encoding = (%v, %v), want (%v, %v)", tc.name, agent, got, tc.wantAgent, tc.wantSelection)
		}
	}
}
