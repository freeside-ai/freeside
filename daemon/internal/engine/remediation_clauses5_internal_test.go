package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRemediationAuthenticationRefusesAStrictSubsetOfTheEffectiveSet(t *testing.T) {
	t.Parallel()
	f := newDriftAuditFixture(t, driftAuditFixtureOptions{
		policy:       map[string]string{"review.drift_audit_after": ""},
		secondRemedy: true,
	})
	f.script(fake.DriftAuditStuck)
	f.reconcile(t)
	state := f.state(t)
	requireOrdinaryRound(t, state)
	if !slices.Equal(state.request.FindingIDs, []domain.FindingID{"finding-b", "finding-c"}) {
		t.Fatalf("dispatched finding IDs = %v, want both remedies", state.request.FindingIDs)
	}
	narrowed := state.request
	narrowed.FindingIDs = []domain.FindingID{"finding-b"}
	payload, err := encodeRemediationRequest(narrowed)
	if err != nil {
		t.Fatal(err)
	}
	putProductionInvocationMarker(t, f, state.request.RunID)
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(f.ctx, string(state.request.InvocationID))
		if err != nil {
			return err
		}
		if _, err := authenticateRemediationInvocationTransition(
			f.ctx, tx, entry, state.request.RunID, state.request.StageID,
		); err != nil {
			t.Fatalf("authenticate the effective set: %v", err)
		}
		entry.Payload = payload
		if _, err := authenticateRemediationInvocationTransition(
			f.ctx, tx, entry, state.request.RunID, state.request.StageID,
		); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("authenticate a strict subset of the routed remedies = %v, want ErrParentKeyMismatch", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnAlternativeRouteNeverAddsARemedy(t *testing.T) {
	t.Parallel()
	entry := modelRouteEntry(t, "finding-a", domain.RouteDefer, domain.ConfidenceHigh)
	artifact, err := domain.NewFindingAdjudication(
		"run-a", 1, adjudicationDigest("1"), adjudicationDigest("2"),
		adjudicationDigest("3"), []domain.FindingAdjudicationEntry{entry}, "",
		time.Date(2026, 8, 24, 3, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "command-remediate-alternative", DeviceID: "device-1",
		ItemID: "item-a", ItemVersion: 1, PRHeadSHA: strings.Repeat("a", 40),
		ArtifactDigests: []domain.Digest{artifact.Digest},
		Action:          domain.ActionChooseAlternativeRoute,
		Message:         `[{"finding_id":"finding-a","route":"remediate"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if routes, err := findingRoutesFromDecision(artifact, &command); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("alternative remediate route = %v, %v, want ErrParentKeyMismatch", routes, err)
	}
}
