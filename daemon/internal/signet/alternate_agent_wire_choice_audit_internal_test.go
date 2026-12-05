package signet

import (
	"encoding/json"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestWireAlternateAgentChoiceRendersLineupDefaultsAsNull(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		choice     domain.AlternateAgentChoice
		wantModel  *string
		wantEffort *string
	}{
		"model and effort left to the lineup": {
			choice: domain.AlternateAgentChoice{EnrollmentID: "enrollment-1"},
		},
		"model chosen, effort left to the lineup": {
			choice:    domain.AlternateAgentChoice{EnrollmentID: "enrollment-1", ModelID: "model-a"},
			wantModel: new("model-a"),
		},
		"effort chosen, model left to the lineup": {
			choice:     domain.AlternateAgentChoice{EnrollmentID: "enrollment-1", Effort: "high"},
			wantEffort: new("high"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(wireAlternateAgentChoice(tc.choice))
			if err != nil {
				t.Fatal(err)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &members); err != nil {
				t.Fatal(err)
			}
			assertNullableMember(t, members, "model_id", tc.wantModel)
			assertNullableMember(t, members, "effort", tc.wantEffort)
		})
	}
}

func assertNullableMember(t *testing.T, members map[string]json.RawMessage, key string, want *string) {
	t.Helper()
	raw, present := members[key]
	if !present {
		t.Fatalf("wire choice has no %q member", key)
	}
	var got *string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%q = %s: %v", key, raw, err)
	}
	switch {
	case want == nil && got != nil:
		t.Fatalf("%q = %q, want null", key, *got)
	case want != nil && (got == nil || *got != *want):
		t.Fatalf("%q = %s, want %q", key, raw, *want)
	}
}
