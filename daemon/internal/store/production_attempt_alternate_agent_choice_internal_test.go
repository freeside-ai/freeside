package store

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func alternateAgentChoiceRecord(selection *domain.TaskLineSelection, agent string) domain.AlternateAgentRetry {
	return domain.AlternateAgentRetry{Selection: selection, Agent: agent}
}

func TestAlternateAgentRecordChosenComparesWhatTheCommandsMessageNames(t *testing.T) {
	t.Parallel()
	v2 := alternateAgentChoiceRecord(&domain.TaskLineSelection{
		EnrollmentID: "enrollment-b", ModelID: "model-b", Effort: "high",
	}, "")
	v1 := alternateAgentChoiceRecord(nil, "claude-b")
	for name, tc := range map[string]struct {
		message string
		record  domain.AlternateAgentRetry
		want    bool
	}{
		"v2 enrollment alone":               {domain.AlternateAgentChoice{EnrollmentID: "enrollment-b"}.Message(), v2, true},
		"v2 enrollment, model, and effort":  {domain.AlternateAgentChoice{EnrollmentID: "enrollment-b", ModelID: "model-b", Effort: "high"}.Message(), v2, true},
		"v2 another enrollment":             {domain.AlternateAgentChoice{EnrollmentID: "enrollment-c"}.Message(), v2, false},
		"v2 another model":                  {domain.AlternateAgentChoice{EnrollmentID: "enrollment-b", ModelID: "model-c"}.Message(), v2, false},
		"v2 another effort":                 {domain.AlternateAgentChoice{EnrollmentID: "enrollment-b", Effort: "low"}.Message(), v2, false},
		"v2 a message that is not a choice": {"enrollment-b", v2, false},
		"v1 the agent's name":               {"claude-b", v1, true},
		"v1 another agent's name":           {"claude-c", v1, false},
		"v1 a choice naming the agent":      {domain.AlternateAgentChoice{EnrollmentID: "claude-b"}.Message(), v1, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := alternateAgentRecordChosen(tc.message, tc.record); got != tc.want {
				t.Fatalf("alternateAgentRecordChosen(%q) = %t, want %t", tc.message, got, tc.want)
			}
		})
	}
}

func TestAlternateAgentRecordOfferedMatchesByEnrollmentForV2AndByAgentForV1(t *testing.T) {
	t.Parallel()
	v2 := alternateAgentChoiceRecord(&domain.TaskLineSelection{EnrollmentID: "enrollment-b"}, "")
	v1 := alternateAgentChoiceRecord(nil, "claude-b")
	for name, tc := range map[string]struct {
		offer  domain.AlternateAgentOffer
		record domain.AlternateAgentRetry
		want   bool
	}{
		"v2 its enrollment":                    {domain.AlternateAgentOffer{Enrollment: "enrollment-b"}, v2, true},
		"v2 another enrollment":                {domain.AlternateAgentOffer{Enrollment: "enrollment-c"}, v2, false},
		"v2 an agent offer naming the same id": {domain.AlternateAgentOffer{Agent: "enrollment-b", Enrollment: "enrollment-b"}, v2, false},
		"v1 its agent":                         {domain.AlternateAgentOffer{Agent: "claude-b"}, v1, true},
		"v1 another agent":                     {domain.AlternateAgentOffer{Agent: "claude-c"}, v1, false},
		"v1 an enrollment offer":               {domain.AlternateAgentOffer{Enrollment: "claude-b"}, v1, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := alternateAgentRecordOffered(tc.offer, tc.record); got != tc.want {
				t.Fatalf("alternateAgentRecordOffered(%+v) = %t, want %t", tc.offer, got, tc.want)
			}
		})
	}
}
