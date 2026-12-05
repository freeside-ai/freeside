package domain_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNewDecisionSurfaceCopiesStructuralFieldsWithCanonicalActions(t *testing.T) {
	item := surfaceItem(t)
	item.RequestedDecision = []domain.Action{
		domain.ActionStop, domain.ActionDiscuss, domain.ActionApprove, domain.ActionDiscuss,
	}
	surface := mustSurface(t, item)
	want := []domain.Action{domain.ActionApprove, domain.ActionDiscuss, domain.ActionStop}
	slices.Sort(want)
	if !slices.Equal(surface.RequestedDecision, want) {
		t.Errorf("RequestedDecision = %v, want sorted and deduplicated %v", surface.RequestedDecision, want)
	}
	if !reflect.DeepEqual(surface.Subject, item.Subject) || surface.PRHeadSHA != item.PRHeadSHA {
		t.Errorf("surface subject %+v head %q, want the item's %+v %q",
			surface.Subject, surface.PRHeadSHA, item.Subject, item.PRHeadSHA)
	}
}

func TestPresentedArtifactDigestsListsASharedDigestOnce(t *testing.T) {
	item := surfaceItem(t)
	item.EvidenceSnapshot = []domain.Artifact{evidenceArtifact(t, "art-evidence", item.AgentClaims[0].Digest)}
	want := []domain.Digest{item.AgentClaims[0].Digest, item.FindingAdjudication.AdjudicationDigest}
	slices.Sort(want)
	if got := domain.PresentedArtifactDigests(item); !slices.Equal(got, want) {
		t.Fatalf("PresentedArtifactDigests = %v, want %v", got, want)
	}
}

func TestNewDecisionSurfaceRefusesAnInvalidAction(t *testing.T) {
	item := surfaceItem(t)
	item.RequestedDecision = append(slices.Clone(item.RequestedDecision), domain.Action("bogus"))
	if _, err := domain.NewDecisionSurface(item); !errors.Is(err, domain.ErrInvalidAction) {
		t.Fatalf("NewDecisionSurface with an invalid action: %v, want ErrInvalidAction", err)
	}
}

func TestDecisionSurfaceDoesNotMatchAnotherItem(t *testing.T) {
	item := surfaceItem(t)
	surface := mustSurface(t, item)
	other := item
	other.ID = "item-other"
	if surface.Matches(other) {
		t.Fatal("a surface matched an item with another id")
	}
}
