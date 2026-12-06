package signet

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestReviewDisputeDecisionTakesNoReasonForAnInternalFinding(t *testing.T) {
	t.Parallel()
	item := domain.AttentionItem{
		ID: "dispute", Type: domain.AttentionReviewDispute, Status: domain.StatusOpen,
		ItemVersion: 1, RequestedDecision: []domain.Action{domain.ActionAdjudicateFindings},
		ReviewDispute: &domain.ReviewDisputeBinding{
			FindingIDs: []domain.FindingID{"internal"},
			Findings: []domain.DisputedFinding{
				{FindingID: "internal", OfferedRoutes: []domain.AdjudicationRoute{domain.RouteRemediate, domain.RouteDecline, domain.RouteDefer}},
			},
		},
	}
	for name, tc := range map[string]struct {
		route  domain.AdjudicationRoute
		reason string
		want   error
	}{
		"defer without a reason":     {domain.RouteDefer, "", nil},
		"defer with a reason":        {domain.RouteDefer, "Tracked in #12.", ErrFindingRouteReasonInvalid},
		"remediate without a reason": {domain.RouteRemediate, "", nil},
		"remediate with a reason":    {domain.RouteRemediate, "Fix it.", ErrFindingRouteReasonInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			message, err := decisionMessage(DecisionPayload{
				Action: domain.ActionAdjudicateFindings,
				FindingRoutes: []FindingRouteChoice{
					{FindingID: "internal", Route: tc.route, Reason: tc.reason},
				},
			})
			if err == nil {
				var command domain.Command
				command, err = domain.NewCommand(domain.CommandInput{
					CommandID: "decide", DeviceID: "device", ItemID: item.ID,
					ItemVersion: item.ItemVersion, Action: domain.ActionAdjudicateFindings, Message: message,
				})
				if err != nil {
					t.Fatal(err)
				}
				err = validateReviewDisputeDecision(command, item)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("internal %s = %v, want %v", name, err, tc.want)
			}
		})
	}
}
