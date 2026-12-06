package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDisputedFindingAdjudicationForGivesAnEngineModelEntryABlock(t *testing.T) {
	t.Parallel()
	entry, err := domain.NewEngineModelAdjudicationEntry("f", domain.GoalRequired,
		domain.ConfidenceHigh, "in scope", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := domain.DisputedFindingAdjudicationFor(&entry, domain.DispatchThresholdHigh)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Lean == nil || *got.Lean != domain.RouteRemediate ||
		got.Confidence != domain.ConfidenceHigh || got.Rationale != "in scope" || got.BelowThreshold {
		t.Fatalf("engine-model block = %+v, want an accepted remediate lean", got)
	}
}

func TestHumanSuccessorKeepsThePredecessorsBatchAndBindings(t *testing.T) {
	t.Parallel()
	decided := time.Date(2026, 10, 13, 14, 0, 0, 0, time.UTC)
	entry := func(id domain.FindingID, route domain.AdjudicationRoute) domain.FindingAdjudicationEntry {
		t.Helper()
		e, err := domain.NewHumanAdjudicationEntry(id, route, "")
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	decision := domain.AdjudicationDecision{
		CommandID: "human-command", ItemID: domain.ProductionFindingAdjudicationItemID("run-human", 1, 1), ItemVersion: 2,
	}
	prior, err := domain.NewHumanFindingAdjudication("run-human", 1, adjDigest("spec"), adjDigest("instruction"),
		adjDigest("policy"), []domain.FindingAdjudicationEntry{
			entry("finding-1", domain.RouteDecline), entry("finding-2", domain.RouteDefer),
		}, decision, decided)
	if err != nil {
		t.Fatal(err)
	}
	next := decision
	next.CommandID, next.ItemVersion = "human-command-2", 3
	successor, err := domain.NewHumanSuccessorFindingAdjudication(prior, []domain.FindingAdjudicationEntry{
		entry("finding-2", domain.RouteDecline), entry("finding-1", domain.RouteDecline),
	}, next, decided.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if successor.RunID != prior.RunID || successor.Round != prior.Round ||
		successor.FindingBatchDigest != prior.FindingBatchDigest ||
		successor.ApprovedSpecDigest != prior.ApprovedSpecDigest ||
		successor.InstructionSnapshotDigest != prior.InstructionSnapshotDigest ||
		successor.ResolvedPolicyDigest != prior.ResolvedPolicyDigest {
		t.Fatal("successor changed the predecessor's run, round, batch, or review bindings")
	}
	if successor.PredecessorDigest == nil || *successor.PredecessorDigest != prior.Digest {
		t.Fatalf("successor predecessor = %v, want %s", successor.PredecessorDigest, prior.Digest)
	}
	_, err = domain.NewHumanSuccessorFindingAdjudication(prior, []domain.FindingAdjudicationEntry{
		entry("finding-1", domain.RouteDecline),
	}, next, decided.Add(time.Hour))
	if !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
		t.Fatalf("successor dropping a finding: %v, want ErrFindingAdjudicationInconsistent", err)
	}
}
