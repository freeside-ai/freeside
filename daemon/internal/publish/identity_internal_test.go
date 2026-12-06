package publish

import "testing"

func TestCandidateBodyBudgetReservesEveryPublisherOwnedSection(t *testing.T) {
	t.Parallel()
	want := maxPullRequestBodyBytes - 6*len("\n\n") - identityMarkerBytes -
		maxRenderedVerificationSectionBytes - maxRenderedAdvisoriesBytes - maxRenderedScopeDecisionBytes -
		maxRenderedSourceReferenceBytes
	if maxCandidateBodyBytes != want {
		t.Fatalf("candidate body budget = %d, want derived %d", maxCandidateBodyBytes, want)
	}
	if maxCandidateBodyBytes != 22406 {
		t.Fatalf("candidate body budget = %d, want the unchanged 22406", maxCandidateBodyBytes)
	}
}
