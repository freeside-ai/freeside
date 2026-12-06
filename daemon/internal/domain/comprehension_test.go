package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func comprehensionSurface(t *testing.T) domain.DecisionSurface {
	t.Helper()
	in := validItemInput(domain.AttentionSpecApproval)
	in.RequestedDecision = []domain.Action{domain.ActionStop, domain.ActionApprove}
	item, err := domain.NewAttentionItem(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mustSurface(t, item)
}

func capabilityContract(t *testing.T, device domain.DeviceID, actions ...domain.Action) domain.ClientCapabilityContract {
	t.Helper()
	contract, err := domain.NewClientCapabilityContract(device, actions)
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

func TestClientCapabilityContractIsOneDigestPerActionSet(t *testing.T) {
	first := capabilityContract(t, "device-1", domain.ActionStop, domain.ActionApprove, domain.ActionStop)
	second := capabilityContract(t, "device-2", domain.ActionApprove, domain.ActionStop)
	if want := []domain.Action{domain.ActionApprove, domain.ActionStop}; !slices.Equal(first.Actions, want) {
		t.Errorf("Actions = %v, want %v", first.Actions, want)
	}
	if first.Digest != second.Digest {
		t.Errorf("one action set on two devices: digests %q and %q", first.Digest, second.Digest)
	}
	for _, tc := range []struct {
		name    string
		actions []domain.Action
		want    error
	}{
		{"empty set", nil, domain.ErrEmptyField},
		{"unknown action", []domain.Action{domain.ActionStop, "teleport"}, domain.ErrInvalidAction},
	} {
		if _, err := domain.NewClientCapabilityContract("device-1", tc.actions); !errors.Is(err, tc.want) {
			t.Errorf("%s: NewClientCapabilityContract = %v, want %v", tc.name, err, tc.want)
		}
	}
	reordered := first
	reordered.Actions = []domain.Action{domain.ActionStop, domain.ActionApprove}
	widened := first
	widened.Actions = []domain.Action{domain.ActionApprove, domain.ActionDismiss, domain.ActionStop}
	for _, tc := range []struct {
		name     string
		contract domain.ClientCapabilityContract
		want     error
	}{
		{"reordered actions", reordered, domain.ErrActionsNotCanonical},
		{"substituted actions", widened, domain.ErrCapabilityContractDigestMismatch},
	} {
		if err := tc.contract.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestDecisionActionSurfaceIsTheDerivedIntersection(t *testing.T) {
	surface := comprehensionSurface(t)
	contract := capabilityContract(t, "device-1", domain.ActionStop, domain.ActionDismiss, domain.ActionApprove)
	derived, err := domain.DeriveDecisionActionSurface("device-1", surface, contract)
	if err != nil {
		t.Fatal(err)
	}
	if want := []domain.Action{domain.ActionApprove, domain.ActionStop}; !slices.Equal(derived.Actions, want) {
		t.Errorf("Actions = %v, want %v", derived.Actions, want)
	}
	if !derived.Offers(domain.ActionStop) || derived.Offers(domain.ActionDismiss) {
		t.Errorf("Offers misreports %v", derived.Actions)
	}
	disjoint, err := domain.DeriveDecisionActionSurface("device-1", surface, capabilityContract(t, "device-1", domain.ActionDismiss))
	if err != nil || len(disjoint.Actions) != 0 {
		t.Errorf("disjoint contract = %v, %v; want an empty surface", disjoint.Actions, err)
	}
	if _, err := domain.DeriveDecisionActionSurface("device-2", surface, contract); !errors.Is(err, domain.ErrDecisionActionSurfaceInconsistent) {
		t.Errorf("another device's contract = %v, want %v", err, domain.ErrDecisionActionSurfaceInconsistent)
	}

	digestOf := func(edit func(*domain.DecisionActionSurface)) domain.Digest {
		t.Helper()
		s := derived
		s.Actions = slices.Clone(derived.Actions)
		edit(&s)
		d, err := s.ComputeDigest()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if digestOf(func(s *domain.DecisionActionSurface) { s.ItemID = "item-2" }) != derived.Digest {
		t.Error("item id moved the digest")
	}
	other := domain.Digest("sha256:" + strings.Repeat("ab", 32))
	for name, edit := range map[string]func(*domain.DecisionActionSurface){
		"device":            func(s *domain.DecisionActionSurface) { s.DeviceID = "device-2" },
		"item surface":      func(s *domain.DecisionActionSurface) { s.ItemDecisionSurfaceDigest = other },
		"client capability": func(s *domain.DecisionActionSurface) { s.ClientCapabilityDigest = other },
		"actions":           func(s *domain.DecisionActionSurface) { s.Actions = []domain.Action{domain.ActionStop} },
	} {
		if digestOf(edit) == derived.Digest {
			t.Errorf("%s did not move the digest", name)
		}
	}

	narrowed := derived
	narrowed.Actions = []domain.Action{domain.ActionStop}
	substituted := derived
	substituted.Digest = other
	for name, s := range map[string]domain.DecisionActionSurface{"action set": narrowed, "digest": substituted} {
		if err := s.Validate(); !errors.Is(err, domain.ErrDecisionActionSurfaceDigestMismatch) {
			t.Errorf("substituted %s: Validate = %v, want %v", name, err, domain.ErrDecisionActionSurfaceDigestMismatch)
		}
	}
}

func TestComprehensionEventCarriesItsKindsReferences(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	surfaceDigest := domain.Digest("sha256:" + strings.Repeat("cd", 32))
	actionSurface := domain.Digest("sha256:" + strings.Repeat("ef", 32))
	event := func(kind domain.ComprehensionEventKind, actionSurface *domain.Digest, commandID string) domain.ComprehensionEventInput {
		return domain.ComprehensionEventInput{
			DeviceID: "device-1", EventID: "event-1", ItemID: "item-1", Kind: kind,
			ItemDecisionSurfaceDigest: surfaceDigest, DecisionActionSurfaceDigest: actionSurface,
			CommandID: commandID, OccurredAt: at, Sequence: 1,
		}
	}
	for _, tc := range []struct {
		name string
		in   domain.ComprehensionEventInput
		want error
	}{
		{"card opened", event(domain.ComprehensionCardOpened, nil, ""), nil},
		{"action taken", event(domain.ComprehensionActionTaken, &actionSurface, "cmd-1"), nil},
		{"override", event(domain.ComprehensionRecommendationOverride, &actionSurface, "cmd-1"), nil},
		{"action taken without a surface", event(domain.ComprehensionActionTaken, nil, "cmd-1"), domain.ErrComprehensionEventInconsistent},
		{"override without a command", event(domain.ComprehensionRecommendationOverride, &actionSurface, ""), domain.ErrComprehensionEventInconsistent},
		{"card opened with a surface", event(domain.ComprehensionCardOpened, &actionSurface, ""), domain.ErrComprehensionEventInconsistent},
		{"card opened with a command", event(domain.ComprehensionCardOpened, nil, "cmd-1"), domain.ErrComprehensionEventInconsistent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := domain.NewComprehensionEvent(tc.in, at.Add(time.Second)); !errors.Is(err, tc.want) {
				t.Fatalf("NewComprehensionEvent = %v, want %v", err, tc.want)
			}
		})
	}
	local := event(domain.ComprehensionCardOpened, nil, "")
	local.OccurredAt = at.In(time.FixedZone("UTC+2", 2*60*60))
	if _, err := domain.NewComprehensionEvent(local, at); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Errorf("non-UTC occurred_at = %v, want %v", err, domain.ErrTimestampNotUTC)
	}
	if _, err := domain.NewComprehensionEvent(event(domain.ComprehensionCardOpened, nil, ""), time.Time{}); !errors.Is(err, domain.ErrMissingTimestamp) {
		t.Errorf("zero received_at = %v, want %v", err, domain.ErrMissingTimestamp)
	}
}

func TestComprehensionDefectReasonIsCapped(t *testing.T) {
	defect := domain.ComprehensionDefect{
		ItemID: "item-1", ClaimDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	for _, tc := range []struct {
		name   string
		reason string
		want   error
	}{
		{"one KiB", strings.Repeat("r", 1<<10), nil},
		{"over one KiB", strings.Repeat("r", 1<<10+1), domain.ErrComprehensionDefectTooLarge},
		{"empty", "", domain.ErrEmptyField},
	} {
		d := defect
		d.Reason = tc.reason
		if err := d.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate = %v, want %v", tc.name, err, tc.want)
		}
	}
}
