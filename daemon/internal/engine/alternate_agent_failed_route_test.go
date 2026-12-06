package engine

import (
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestACapacityFailureOffersAnEnrollmentOnAnotherRouteThanTheFailedOnes(t *testing.T) {
	t.Parallel()
	const otherRoute = "anthropic-other-route"
	f := newAgentAdmissionFixture(t)
	tree := f.selection.Tree
	tree.Routes = append(append([]agenttree.Route{}, tree.Routes...),
		agenttree.Route{Name: otherRoute, Fragment: tree.Routes[0].Fragment})
	f.useTree(t, tree)
	failure := f.failImplementer(t, domain.FailureCauseServiceCapacity)
	sameRoute := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{identity: "same-route", enrollment: "same-route/claude_code"})
	other := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{
		identity: "other-route", enrollment: "other-route/claude_code", route: otherRoute,
	})
	want := []domain.AlternateAgentOffer{{
		Enrollment: other.ID, Pool: "identity:other-route", Harness: domain.HarnessClientClaudeCode,
		Model: "claude-implementer-test", Qualification: domain.AlternateAgentDifferentRoute,
	}}
	if got := f.offers(t, failure); !reflect.DeepEqual(got, want) {
		t.Fatalf("capacity offers = %+v, want only %s on %s and not %s on the failed route",
			got, other.ID, otherRoute, sameRoute.ID)
	}
}
