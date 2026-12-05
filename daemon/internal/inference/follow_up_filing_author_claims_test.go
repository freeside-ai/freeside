package inference_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

func TestFollowUpFilingAuthorAcceptsEveryFieldAtItsCapFullyEscaped(t *testing.T) {
	answer := map[string]string{
		"title":              strings.Repeat(`"`, domain.MaxFollowUpFilingTitleBytes),
		"objective":          strings.Repeat(`"`, domain.MaxFollowUpFilingObjectiveBytes),
		"non_goals":          strings.Repeat(`"`, domain.MaxFollowUpFilingNonGoalsBytes),
		"affected_contracts": strings.Repeat(`"`, domain.MaxFollowUpFilingAffectedContractsBytes),
		"acceptance":         strings.Repeat(`"`, domain.MaxFollowUpFilingAcceptanceBytes),
		"scope":              strings.Repeat(`"`, domain.MaxFollowUpFilingScopeBytes),
		"kind":               string(domain.FollowUpFilingKindFix),
	}
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	client, _, _ := testClient(t, scriptedAuthor(string(body)), 10)
	draft, err := client.AuthorFollowUpFiling(context.Background(), "project-1", "run-1", followUpFilingAuthorInput())
	if err != nil {
		t.Fatalf("an answer of %d bytes with every field at its cap: %v", len(body), err)
	}
	if len(draft.Objective) != domain.MaxFollowUpFilingObjectiveBytes {
		t.Fatalf("objective = %d bytes", len(draft.Objective))
	}
}

func TestFollowUpFilingAuthorRefusalNamesTheFieldWithoutItsText(t *testing.T) {
	site := inference.FollowUpFilingAuthorSite(testBudget(10))
	marker := "agent-marker-5c1e"
	for key, value := range map[string]string{
		"title":     marker + "\n" + marker,
		"objective": marker + strings.Repeat("x", domain.MaxFollowUpFilingObjectiveBytes),
		"scope":     marker + "\t",
	} {
		t.Run(key, func(t *testing.T) {
			err := site.ValidateOutput([]byte(authorAnswer(t, key, value)))
			if err == nil {
				t.Fatal("an invalid field passed the output schema")
			}
			if strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), key) {
				t.Fatalf("refusal = %v, want the field name %q and none of its text", err, key)
			}
		})
	}
}
