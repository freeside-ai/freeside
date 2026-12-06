package domain_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func TestReviewDisputeRoutesRespectCanonicalScope(t *testing.T) {
	for _, path := range []string{"daemon/a.go", "app/a.go", "daemon/../app/a.go", "daemon//a.go", "/daemon/a.go", "daemon/./a.go", "daemon/a\\b.go", "daemon/a\n.go"} {
		finding := domain.Finding{Location: &domain.FindingLocation{Path: path}}
		routes := domain.ReviewDisputeRoutes(finding, []string{"daemon/**"}, false)
		if slices.Contains(routes, domain.RouteRemediate) != (path == "daemon/a.go") {
			t.Errorf("%q routes = %v", path, routes)
		}
	}
	if slices.Contains(domain.ReviewDisputeRoutes(domain.Finding{}, []string{"**"}, false), domain.RouteRemediate) {
		t.Fatal("locationless remediation offered")
	}
}

func TestHumanAdjudicationEntryCarriesTheReason(t *testing.T) {
	entry, err := domain.NewHumanAdjudicationEntry("finding-1", domain.RouteDecline, "The handle is closed by the caller.")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Rationale != "The handle is closed by the caller." || entry.HumanReason() != entry.Rationale {
		t.Fatalf("entry = %#v", entry)
	}
	body, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "finding_adjudication_entry_human_reason", append(body, '\n'))
	reasonless, err := domain.NewHumanAdjudicationEntry("finding-1", domain.RouteDefer, "")
	if err != nil || reasonless.Rationale != domain.HumanAdjudicationRationale || reasonless.HumanReason() != "" {
		t.Fatalf("reasonless entry = %#v, %v", reasonless, err)
	}
	model := domain.FindingAdjudicationEntry{Producer: domain.AdjudicationProducerModel, Rationale: "A model's view."}
	if model.HumanReason() != "" {
		t.Fatal("a model rationale read as a person's reason")
	}
	for name, tc := range map[string]struct {
		route  domain.AdjudicationRoute
		reason string
	}{
		"remediate":  {domain.RouteRemediate, "Fix it."},
		"untrimmed":  {domain.RouteDecline, " why"},
		"blank":      {domain.RouteDecline, " "},
		"invalid":    {domain.RouteDecline, "why \xff"},
		"over bound": {domain.RouteDefer, strings.Repeat("x", domain.MaxHumanAdjudicationReasonBytes+1)},
	} {
		if _, err := domain.NewHumanAdjudicationEntry("finding-1", tc.route, tc.reason); !errors.Is(err, domain.ErrInvalidHumanAdjudicationReason) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestReviewDisputeBindingPreservesUnfingerprintableMessage(t *testing.T) {
	row := domain.DisputedFinding{
		FindingID: "finding-1", Message: " \t\n", Severity: domain.FindingSeverityP1,
		OfferedRoutes: []domain.AdjudicationRoute{domain.RouteDecline, domain.RouteDefer},
	}
	binding := domain.ReviewDisputeBinding{
		RunID: "run-human", Round: 1, FindingIDs: []domain.FindingID{row.FindingID},
		CompletionEvidence: adjDigest("completion"), Findings: []domain.DisputedFinding{row},
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("unfingerprintable message rejected: %v", err)
	}
}

func TestHumanFindingAdjudicationGoldenAndRoundTrip(t *testing.T) {
	decision := domain.AdjudicationDecision{CommandID: "human-command", ItemID: domain.ProductionFindingAdjudicationItemID("run-human", 1, 1), ItemVersion: 2}
	entry, err := domain.NewHumanAdjudicationEntry("finding-1", domain.RouteDecline, "")
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := domain.NewHumanFindingAdjudication("run-human", 1, adjDigest("spec"), adjDigest("instruction"), adjDigest("policy"),
		[]domain.FindingAdjudicationEntry{entry}, decision, time.Date(2026, 10, 13, 14, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.MarshalIndent(artifact, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "finding_adjudication_human", append(body, '\n'))
	var decoded domain.FindingAdjudication
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatal(err)
	}
	if decoded.Digest != artifact.Digest {
		t.Fatal("human round-trip changed digest")
	}
	row := domain.DisputedFinding{
		FindingID: "finding-1", Message: "The update can be applied twice.", Severity: domain.FindingSeverityP1,
		Location:      &domain.FindingLocation{Path: "daemon/update.go", StartLine: 42, EndLine: 45},
		External:      &domain.DisputedFindingExternal{ReviewerLogin: "reviewer", ThreadID: "thread-1"},
		OfferedRoutes: []domain.AdjudicationRoute{domain.RouteRemediate, domain.RouteDecline, domain.RouteDefer},
		Adjudication: &domain.DisputedFindingAdjudication{
			Lean: ptr(domain.RouteRemediate), Confidence: domain.ConfidenceMedium,
			Rationale: "The spec requires idempotent updates.", BelowThreshold: true,
		},
	}
	binding := domain.ReviewDisputeBinding{RunID: "run-human", Round: 1, FindingIDs: []domain.FindingID{row.FindingID}, CompletionEvidence: adjDigest("completion"), Findings: []domain.DisputedFinding{row}}
	if err := binding.Validate(); err != nil {
		t.Fatal(err)
	}
	body, err = json.MarshalIndent(row, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "disputed_finding", append(body, '\n'))
	binding.FindingIDs = append(binding.FindingIDs, "finding-2")
	if err := binding.Validate(); err != nil {
		t.Fatalf("proper subset rejected: %v", err)
	}
	for name, mutate := range map[string]func(*domain.ReviewDisputeBinding){
		"duplicate": func(b *domain.ReviewDisputeBinding) {
			b.Findings = append(b.Findings, b.Findings[0])
			b.FindingIDs = append(b.FindingIDs, "finding-3")
		},
		"unbound":        func(b *domain.ReviewDisputeBinding) { b.Findings[0].FindingID = "foreign" },
		"empty message":  func(b *domain.ReviewDisputeBinding) { b.Findings[0].Message = "" },
		"missing routes": func(b *domain.ReviewDisputeBinding) { b.Findings[0].OfferedRoutes = nil },
		"invalid route": func(b *domain.ReviewDisputeBinding) {
			b.Findings[0].OfferedRoutes = []domain.AdjudicationRoute{domain.RouteDispute}
		},
		"empty rationale": func(b *domain.ReviewDisputeBinding) {
			b.Findings[0].Adjudication = &domain.DisputedFindingAdjudication{Confidence: domain.ConfidenceLow, Rationale: " "}
		},
		"invalid confidence": func(b *domain.ReviewDisputeBinding) {
			b.Findings[0].Adjudication = &domain.DisputedFindingAdjudication{Confidence: "certain", Rationale: "x"}
		},
		"invalid lean": func(b *domain.ReviewDisputeBinding) {
			b.Findings[0].Adjudication = &domain.DisputedFindingAdjudication{
				Lean: ptr(domain.AdjudicationRoute("ship")), Confidence: domain.ConfidenceLow, Rationale: "x",
			}
		},
		"parking settled route": func(b *domain.ReviewDisputeBinding) {
			settled := b.Findings[0]
			settled.FindingID, settled.SettledRoute = "finding-2", ptr(domain.RouteParkUnknown)
			b.Findings = append(b.Findings, settled)
		},
		"every row settled": func(b *domain.ReviewDisputeBinding) { b.Findings[0].SettledRoute = ptr(domain.RouteDecline) },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := binding
			candidate.Findings = slices.Clone(binding.Findings)
			mutate(&candidate)
			if candidate.Validate() == nil {
				t.Fatal("invalid subset accepted")
			}
		})
	}
}

func TestSettledDisputeRouteFollowsTheOneRule(t *testing.T) {
	t.Parallel()
	external := &domain.ExternalFindingProvenance{ReviewerLogin: "reviewer", ThreadID: "thread-1"}
	model := func(route domain.AdjudicationRoute, confidence domain.AdjudicationConfidence) domain.FindingAdjudicationEntry {
		goal, compatibility := domain.GoalContradictory, (*domain.ProposedCompatibility)(nil)
		if route == domain.RouteDefer {
			goal = domain.GoalAdjacent
		}
		if route == domain.RouteParkUnknown {
			unknown := domain.ProposedUnknown
			goal, compatibility = domain.GoalRequired, &unknown
		}
		entry, err := domain.NewModelAdjudicationEntry("f", goal, compatibility, route, confidence, "why", nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	remediate, err := domain.NewEngineModelAdjudicationEntry("f", domain.GoalRequired, domain.ConfidenceHigh, "fix it", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		entry   domain.FindingAdjudicationEntry
		finding domain.Finding
		settled *domain.AdjudicationRoute
	}{
		"confident minor decline":      {model(domain.RouteDecline, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP2}, ptr(domain.RouteDecline)},
		"confident rated external":     {model(domain.RouteDefer, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP3, External: external, Message: "[P3] rename"}, ptr(domain.RouteDefer)},
		"confident remediation":        {remediate, domain.Finding{Severity: domain.FindingSeverityP1}, ptr(domain.RouteRemediate)},
		"below threshold":              {model(domain.RouteDecline, domain.ConfidenceMedium), domain.Finding{Severity: domain.FindingSeverityP2}, nil},
		"dispute":                      {model(domain.RouteDispute, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP2}, nil},
		"accepted park":                {model(domain.RouteParkUnknown, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP2}, nil},
		"high severity decline":        {model(domain.RouteDecline, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP1}, nil},
		"unrated external defer":       {model(domain.RouteDefer, domain.ConfidenceHigh), domain.Finding{External: external, Message: "rename"}, nil},
		"blocking-labeled external":    {model(domain.RouteDecline, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP3, External: external, Message: "[P3, blocking] Declare 401"}, nil},
		"blocking label from Freeside": {model(domain.RouteDecline, domain.ConfidenceHigh), domain.Finding{Severity: domain.FindingSeverityP3, Message: "[P3, blocking] Declare 401"}, ptr(domain.RouteDecline)},
	} {
		t.Run(name, func(t *testing.T) {
			tc.finding.ID = "f"
			artifact := &domain.FindingAdjudication{Entries: []domain.FindingAdjudicationEntry{tc.entry}}
			got, err := domain.SettledDisputeRouteIn(artifact, tc.finding, domain.DispatchThresholdHigh)
			if err != nil || !reflect.DeepEqual(got, tc.settled) {
				t.Fatalf("settled = %v, %v; want %v", got, err, tc.settled)
			}
		})
	}
	for name, artifact := range map[string]*domain.FindingAdjudication{
		"no artifact": nil,
		"no entry":    {Entries: []domain.FindingAdjudicationEntry{remediate}},
	} {
		if got, err := domain.SettledDisputeRouteIn(artifact, domain.Finding{ID: "other"}, domain.DispatchThresholdHigh); got != nil || err != nil {
			t.Errorf("%s: settled = %v, %v", name, got, err)
		}
	}
}

func TestDisputedFindingAdjudicationFor(t *testing.T) {
	t.Parallel()
	unknown := domain.ProposedUnknown
	noLean, err := domain.NewModelAdjudicationEntry("f", domain.GoalRequired, &unknown,
		domain.RouteParkUnknown, domain.ConfidenceLow, "no route fits", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	decline, err := domain.NewModelAdjudicationEntry("f", domain.GoalContradictory, nil,
		domain.RouteDecline, domain.ConfidenceHigh, "contradicts the spec", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := domain.NewEngineAdjudicationEntry("f", domain.GoalRequired,
		ptr(domain.CompatibilityAllowed), domain.RouteRemediate, "in scope", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	human, err := domain.NewHumanAdjudicationEntry("f", domain.RouteDefer, "")
	if err != nil {
		t.Fatal(err)
	}
	demoted := demotedRemediationFixture(t)
	for _, tc := range []struct {
		name  string
		entry *domain.FindingAdjudicationEntry
		want  *domain.DisputedFindingAdjudication
	}{
		{"no entry", nil, nil},
		{"engine fact", &engine, nil},
		{"human decision", &human, nil},
		{"demoted lean", &demoted, &domain.DisputedFindingAdjudication{
			Lean: ptr(domain.RouteRemediate), Confidence: domain.ConfidenceMedium,
			Rationale: demoted.Rationale, BelowThreshold: true,
		}},
		{"unknown answer", &noLean, &domain.DisputedFindingAdjudication{
			Confidence: domain.ConfidenceLow, Rationale: "no route fits", BelowThreshold: true,
		}},
		{"accepted decline", &decline, &domain.DisputedFindingAdjudication{
			Lean: ptr(domain.RouteDecline), Confidence: domain.ConfidenceHigh,
			Rationale: "contradicts the spec", BelowThreshold: false,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.DisputedFindingAdjudicationFor(tc.entry, domain.DispatchThresholdHigh)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("block = %+v, want %+v", got, tc.want)
			}
		})
	}
	if _, err := domain.DisputedFindingAdjudicationFor(&decline, "sometimes"); err == nil {
		t.Fatal("invalid threshold accepted")
	}
}

func TestReviewDisputeBindingMatchesToleratesOnlyLegacyRows(t *testing.T) {
	t.Parallel()
	block := &domain.DisputedFindingAdjudication{
		Lean: ptr(domain.RouteRemediate), Confidence: domain.ConfidenceMedium, Rationale: "x", BelowThreshold: true,
	}
	derived := &domain.ReviewDisputeBinding{
		RunID: "run", Round: 1, FindingIDs: []domain.FindingID{"f"}, CompletionEvidence: adjDigest("c"),
		Findings: []domain.DisputedFinding{{
			FindingID: "f", Message: "m", OfferedRoutes: []domain.AdjudicationRoute{domain.RouteDecline},
			Adjudication: block,
		}},
	}
	withRow := func(row domain.DisputedFinding) *domain.ReviewDisputeBinding {
		out := *derived
		out.Findings = []domain.DisputedFinding{row}
		return &out
	}
	legacy := derived.Findings[0]
	legacy.Adjudication = nil
	if !domain.ReviewDisputeBindingMatches(withRow(legacy), derived) {
		t.Fatal("legacy row without a block rejected")
	}
	if domain.ReviewDisputeBindingMatches(derived, withRow(legacy)) {
		t.Fatal("stored block accepted where none is derived")
	}
	other := derived.Findings[0]
	changed := *block
	changed.BelowThreshold = false
	other.Adjudication = &changed
	if domain.ReviewDisputeBindingMatches(withRow(other), derived) {
		t.Fatal("different block accepted")
	}
	legacy.OfferedRoutes = []domain.AdjudicationRoute{domain.RouteDefer}
	if domain.ReviewDisputeBindingMatches(withRow(legacy), derived) {
		t.Fatal("legacy tolerance relaxed another field")
	}
	if !domain.ReviewDisputeBindingMatches(nil, nil) || domain.ReviewDisputeBindingMatches(nil, derived) {
		t.Fatal("nil bindings mismatched")
	}
}

func TestDisputedFindingAdjudicationInIsNilWithoutAnArtifactOrEntry(t *testing.T) {
	t.Parallel()
	decline, err := domain.NewModelAdjudicationEntry("f", domain.GoalContradictory, nil,
		domain.RouteDecline, domain.ConfidenceHigh, "contradicts the spec", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	artifact := &domain.FindingAdjudication{Entries: []domain.FindingAdjudicationEntry{decline}}
	for name, tc := range map[string]struct {
		artifact *domain.FindingAdjudication
		id       domain.FindingID
	}{
		"no artifact": {nil, "f"},
		"no entry":    {artifact, "external-unjudged"},
	} {
		if got, err := domain.DisputedFindingAdjudicationIn(tc.artifact, tc.id, domain.DispatchThresholdHigh); got != nil || err != nil {
			t.Errorf("%s: block = %+v, %v; want nil", name, got, err)
		}
	}
	got, err := domain.DisputedFindingAdjudicationIn(artifact, "f", domain.DispatchThresholdHigh)
	if err != nil || got == nil || got.Lean == nil || *got.Lean != domain.RouteDecline {
		t.Fatalf("judged finding block = %+v, %v", got, err)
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
