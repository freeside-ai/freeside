package engine

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDuplicateSearchFindingTextQuotesAnExternalFinding(t *testing.T) {
	t.Parallel()
	finding := domain.Finding{
		ID: "review-0a1b", Message: "Retry budget is unbounded",
		Location: &domain.FindingLocation{Path: "daemon/a.go", StartLine: 4, EndLine: 9},
		External: &domain.ExternalFindingProvenance{ReviewerLogin: "maintainer"},
	}
	text, err := duplicateSearchFindingText(finding, domain.FindingAdjudicationEntry{Rationale: "adjacent"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `"external_finding":`) || strings.Contains(text, `"message":`) {
		t.Fatalf("finding text = %s, want the external quote and no bare message", text)
	}
}
