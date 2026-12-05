package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestFallbackDisputeCardLeavesEveryRowForAnAnswer(t *testing.T) {
	t.Parallel()
	f := newFindingAdjudicationFixtureWithOptions(t, domain.FindingSeverityP1, nil, "low", "high",
		findingAdjudicationFixtureOptions{extraFindingIDs: []domain.FindingID{"finding-minor"}, extraFindingSeverity: domain.FindingSeverityP2})
	f.workflow.findingAdjudicator = &scriptedFindingAdjudicator{entries: []domain.FindingAdjudicationEntry{
		modelRouteEntry(t, f.finding.ID, domain.RouteDecline, domain.ConfidenceHigh),
		modelRouteEntry(t, "finding-minor", domain.RouteDecline, domain.ConfidenceHigh),
	}}
	if _, err := f.workflow.reconcileFindingAdjudication(f.ctx, f.task, f.binding, f.record, f.baseRoot, f.headRoot); err != nil {
		t.Fatal(err)
	}
	all := []domain.FindingID{f.finding.ID, "finding-minor"}

	perFinding, err := f.workflow.routedReviewDisputeBinding(f.ctx, f.task, f.record, all)
	if err != nil {
		t.Fatal(err)
	}
	settled := 0
	for _, row := range perFinding.Findings {
		if row.SettledRoute != nil {
			settled++
		}
	}
	if settled == 0 {
		t.Fatalf("per-finding card settles no row, so the fallback case below proves nothing: %#v", perFinding.Findings)
	}

	fallback, err := f.workflow.routedReviewDisputeBinding(f.ctx, f.task, f.record, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(fallback.Findings) != len(all) {
		t.Fatalf("fallback card lists %d rows, want %d", len(fallback.Findings), len(all))
	}
	for _, row := range fallback.Findings {
		if row.SettledRoute != nil {
			t.Errorf("fallback card row %q carries settled route %q, want every row left for an answer",
				row.FindingID, *row.SettledRoute)
		}
	}
}
