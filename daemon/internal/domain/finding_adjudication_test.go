package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func adjDigest(seed string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(seed)))
}

func TestAcceptFindingAdjudication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		routes []domain.AdjudicationRoute
		want   domain.FindingAdjudicationAcceptance
	}{
		{"remediate", []domain.AdjudicationRoute{domain.RouteRemediate}, domain.FindingAdjudicationAcceptance{Remediates: true}},
		{"all remediate", []domain.AdjudicationRoute{domain.RouteRemediate, domain.RouteRemediate}, domain.FindingAdjudicationAcceptance{Remediates: true}},
		{"defer and decline", []domain.AdjudicationRoute{domain.RouteDefer, domain.RouteDecline}, domain.FindingAdjudicationAcceptance{}},
		{"remediate and defer", []domain.AdjudicationRoute{domain.RouteRemediate, domain.RouteDefer}, domain.FindingAdjudicationAcceptance{Remediates: true}},
		{"dispute", []domain.AdjudicationRoute{domain.RouteDispute, domain.RouteRemediate, domain.RouteDefer}, domain.FindingAdjudicationAcceptance{ParksRun: true, Halted: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := make([]domain.FindingAdjudicationEntry, len(tc.routes))
			for i, route := range tc.routes {
				entries[i].Route = route
			}
			if got := domain.AcceptFindingAdjudication(entries); got != tc.want {
				t.Fatalf("accept = %+v, want %+v", got, tc.want)
			}
		})
	}
	for _, route := range []domain.AdjudicationRoute{
		domain.RouteParkRevision, domain.RouteParkSeparateWork, domain.RouteAttentionHumanDecision,
		domain.RouteParkUnknown, domain.RouteAttentionUnclear,
	} {
		t.Run(string(route), func(t *testing.T) {
			entries := []domain.FindingAdjudicationEntry{{Route: route}}
			want := domain.FindingAdjudicationAcceptance{ParksRun: true}
			if got := domain.AcceptFindingAdjudication(entries); got != want {
				t.Fatalf("single park = %+v, want %+v", got, want)
			}
			entries = append(entries, domain.FindingAdjudicationEntry{Route: domain.RouteRemediate})
			if got := domain.AcceptFindingAdjudication(entries); got != want {
				t.Fatalf("mixed park = %+v, want %+v", got, want)
			}
		})
	}
}

func TestAdjudicationEnumRegistrationReferences(t *testing.T) {
	t.Parallel()
	if len(domain.AllGoalRelationships) != 4 ||
		len(domain.AllWorkUnitCompatibilities) != 5 ||
		len(domain.AllProposedCompatibilities) != 4 ||
		len(domain.AllAdjudicationRoutes) != 9 ||
		len(domain.AllAdjudicationProducers) != 4 ||
		len(domain.AllAdjudicationConfidences) != 3 ||
		len(domain.AllDispatchThresholds) != 2 {
		t.Fatalf("adjudication vocabulary sizes changed; update the §7 fixtures")
	}
	if domain.DefaultDispatchThreshold != domain.DispatchThresholdHigh {
		t.Fatalf("default dispatch threshold = %q, want high", domain.DefaultDispatchThreshold)
	}
}

func TestResolvedDispatchThresholdFallsBackToTheDefault(t *testing.T) {
	t.Parallel()
	key := domain.FindingConfidenceThresholdKey
	selecting := func(value string) domain.ResolvedPolicy {
		return domain.ResolvedPolicy{Keys: []domain.PolicyKey{
			{Key: "review.other", Value: string(domain.DispatchThresholdMedium)},
			{Key: key, Value: value},
		}}
	}
	cases := []struct {
		name   string
		policy domain.ResolvedPolicy
		want   domain.DispatchThreshold
	}{
		{"absent key", domain.ResolvedPolicy{Keys: []domain.PolicyKey{{Key: "review.other", Value: "medium"}}}, domain.DefaultDispatchThreshold},
		{"medium", selecting("medium"), domain.DispatchThresholdMedium},
		{"high", selecting("high"), domain.DispatchThresholdHigh},
		{"below the bound", selecting("low"), domain.DefaultDispatchThreshold},
		{"empty value", selecting(""), domain.DefaultDispatchThreshold},
	}
	for _, tc := range cases {
		if got := domain.ResolvedDispatchThreshold(tc.policy, key); got != tc.want {
			t.Errorf("%s: ResolvedDispatchThreshold = %q, want %q", tc.name, got, tc.want)
		}
	}
}

var validAdjudicationRows = map[[3]string]struct{}{
	{"required", "allowed", "remediate"}:                                {},
	{"required", "work_unit_revision_required", "park_revision"}:        {},
	{"required", "separate_work_required", "park_separate_work"}:        {},
	{"required", "human_decision_required", "attention_human_decision"}: {},
	{"required", "unknown", "park_unknown"}:                             {},
	{"adjacent", "", "defer"}:                                           {},
	{"contradictory", "", "decline"}:                                    {},
	{"contradictory", "", "dispute"}:                                    {},
	{"unclear", "", "attention_unclear"}:                                {},
}

var engineFastPathRows = map[[3]string]struct{}{
	{"required", "allowed", "remediate"}: {},
}

func TestAdjudicationRowCrossProduct(t *testing.T) {
	t.Parallel()
	compatOptions := []*domain.WorkUnitCompatibility{nil}
	for _, c := range domain.AllWorkUnitCompatibilities {
		compatOptions = append(compatOptions, ptr(c))
	}
	allowedRow := [3]string{"required", "allowed", "remediate"}
	for _, producer := range domain.AllAdjudicationProducers {
		valid := 0
		for _, goal := range domain.AllGoalRelationships {
			for _, compat := range compatOptions {
				for _, route := range domain.AllAdjudicationRoutes {
					compatKey := ""
					if compat != nil {
						compatKey = string(*compat)
					}
					key := [3]string{string(goal), compatKey, string(route)}
					_, rowValid := validAdjudicationRows[key]
					wantValid := rowValid
					switch producer {
					case domain.AdjudicationProducerHuman:
						wantValid = wantValid && (route == domain.RouteRemediate || route == domain.RouteDecline || route == domain.RouteDefer)
					case domain.AdjudicationProducerEngine:
						_, engineOK := engineFastPathRows[key]
						wantValid = wantValid && engineOK
					case domain.AdjudicationProducerModel:
						wantValid = wantValid && key != allowedRow
					case domain.AdjudicationProducerEngineModel:
						_, engineOK := engineFastPathRows[key]
						wantValid = wantValid && engineOK
					}
					entry := domain.FindingAdjudicationEntry{
						FindingID: "finding-a", Producer: producer,
						GoalRelationship: goal, Compatibility: compat, Route: route,
						Rationale: "because",
					}
					if producer == domain.AdjudicationProducerModel ||
						producer == domain.AdjudicationProducerEngineModel {
						entry.Confidence = ptr(domain.ConfidenceHigh)
					}
					err := entry.Validate()
					if wantValid {
						valid++
						if err != nil {
							t.Errorf("producer %s row %v: want valid, got %v", producer, key, err)
						}
					} else if err == nil {
						t.Errorf("producer %s row %v: want rejected, got valid", producer, key)
					}
				}
			}
		}
		want := len(engineFastPathRows)
		if producer == domain.AdjudicationProducerModel {
			want = len(validAdjudicationRows) - 1
		}
		if producer == domain.AdjudicationProducerHuman {
			want = 3
		}
		if valid != want {
			t.Fatalf("producer %s validated %d rows, want %d", producer, valid, want)
		}
	}
}

func TestEngineEntryRestrictedToFastPath(t *testing.T) {
	t.Parallel()
	rejected := []struct {
		name   string
		goal   domain.GoalRelationship
		compat *domain.WorkUnitCompatibility
		route  domain.AdjudicationRoute
	}{
		{"adjacent deferral", domain.GoalAdjacent, nil, domain.RouteDefer},
		{"contradictory decline", domain.GoalContradictory, nil, domain.RouteDecline},
		{"contradictory dispute", domain.GoalContradictory, nil, domain.RouteDispute},
		{"unclear attention", domain.GoalUnclear, nil, domain.RouteAttentionUnclear},
		{"unknown park", domain.GoalRequired, ptr(domain.CompatibilityUnknown), domain.RouteParkUnknown},
		{"human decision", domain.GoalRequired, ptr(domain.CompatibilityHumanDecision), domain.RouteAttentionHumanDecision},
		{"work unit revision", domain.GoalRequired, ptr(domain.CompatibilityWorkUnitRevision), domain.RouteParkRevision},
		{"separate work", domain.GoalRequired, ptr(domain.CompatibilitySeparateWork), domain.RouteParkSeparateWork},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			entry := domain.FindingAdjudicationEntry{
				FindingID: "f", Producer: domain.AdjudicationProducerEngine,
				GoalRelationship: tc.goal, Compatibility: tc.compat, Route: tc.route, Rationale: "x",
			}
			if err := entry.Validate(); !errors.Is(err, domain.ErrEngineEntryNonDeterministicRow) {
				t.Fatalf("engine+%s: got %v, want ErrEngineEntryNonDeterministicRow", tc.name, err)
			}
		})
	}
	remediate := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerEngine,
		GoalRelationship: domain.GoalRequired, Compatibility: ptr(domain.CompatibilityAllowed),
		Route: domain.RouteRemediate, Rationale: "x",
	}
	if err := remediate.Validate(); err != nil {
		t.Errorf("engine+required+allowed+remediate: got %v, want valid", err)
	}
}

func TestAdjudicationProducerAndConfidenceRules(t *testing.T) {
	t.Parallel()
	required := ptr(domain.CompatibilityUnknown)

	modelAllowed := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerModel,
		GoalRelationship: domain.GoalRequired, Compatibility: ptr(domain.CompatibilityAllowed),
		Route: domain.RouteRemediate, Rationale: "x", Confidence: ptr(domain.ConfidenceHigh),
	}
	if err := modelAllowed.Validate(); !errors.Is(err, domain.ErrModelEntryMintsAllowed) {
		t.Errorf("model+allowed: got %v, want ErrModelEntryMintsAllowed", err)
	}

	engineWithConfidence := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerEngine,
		GoalRelationship: domain.GoalRequired, Compatibility: ptr(domain.CompatibilityAllowed),
		Route: domain.RouteRemediate, Rationale: "x", Confidence: ptr(domain.ConfidenceHigh),
	}
	if err := engineWithConfidence.Validate(); !errors.Is(err, domain.ErrAdjudicationConfidenceMisplaced) {
		t.Errorf("engine+confidence: got %v, want ErrAdjudicationConfidenceMisplaced", err)
	}
	modelNoConfidence := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerModel,
		GoalRelationship: domain.GoalRequired, Compatibility: required,
		Route: domain.RouteParkUnknown, Rationale: "x",
	}
	if err := modelNoConfidence.Validate(); !errors.Is(err, domain.ErrAdjudicationConfidenceMisplaced) {
		t.Errorf("model-no-confidence: got %v, want ErrAdjudicationConfidenceMisplaced", err)
	}
	engineModelNoConfidence, err := domain.NewEngineModelAdjudicationEntry(
		"f", domain.GoalRequired, domain.ConfidenceHigh, "x", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("engine-model entry construct: %v", err)
	}
	engineModelNoConfidence.Confidence = nil
	if err := engineModelNoConfidence.Validate(); !errors.Is(err, domain.ErrAdjudicationConfidenceMisplaced) {
		t.Errorf("engine-model-no-confidence: got %v, want ErrAdjudicationConfidenceMisplaced", err)
	}
	humanWithConfidence, err := domain.NewHumanAdjudicationEntry("f", domain.RouteDecline, "x")
	if err != nil {
		t.Fatalf("human entry construct: %v", err)
	}
	humanWithConfidence.Confidence = ptr(domain.ConfidenceHigh)
	if err := humanWithConfidence.Validate(); !errors.Is(err, domain.ErrAdjudicationConfidenceMisplaced) {
		t.Errorf("human+confidence: got %v, want ErrAdjudicationConfidenceMisplaced", err)
	}

	entry, err := domain.NewModelAdjudicationEntry(
		"f", domain.GoalRequired, ptr(domain.ProposedWorkUnitRevision),
		domain.RouteParkRevision, domain.ConfidenceHigh, "x", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("model entry construct: %v", err)
	}
	if entry.Compatibility == nil || *entry.Compatibility != domain.CompatibilityWorkUnitRevision {
		t.Errorf("widened compatibility = %v, want work_unit_revision_required", entry.Compatibility)
	}

	mixed, err := domain.NewEngineModelAdjudicationEntry(
		"f", domain.GoalRequired, domain.ConfidenceHigh, "x", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("engine-model entry construct: %v", err)
	}
	if mixed.Compatibility == nil || *mixed.Compatibility != domain.CompatibilityAllowed ||
		mixed.Route != domain.RouteRemediate || mixed.Confidence == nil {
		t.Errorf("engine-model entry = %+v, want allowed remediation with confidence", mixed)
	}
	if _, err := domain.NewEngineModelAdjudicationEntry(
		"f", domain.GoalAdjacent, domain.ConfidenceHigh, "x", nil, nil, nil, nil, nil,
	); !errors.Is(err, domain.ErrAdjudicationAxisMismatch) {
		t.Errorf("engine-model adjacent = %v, want ErrAdjudicationAxisMismatch", err)
	}
	forgedMixed := mixed
	forgedMixed.Compatibility = ptr(domain.CompatibilityUnknown)
	forgedMixed.Route = domain.RouteParkUnknown
	if err := forgedMixed.Validate(); !errors.Is(err, domain.ErrEngineModelEntryNonRemediationRow) {
		t.Errorf("forged engine-model row = %v, want ErrEngineModelEntryNonRemediationRow", err)
	}
}

func TestAdjudicationEntryRejectsInvalidUTF8FreeText(t *testing.T) {
	t.Parallel()
	base := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerEngine,
		GoalRelationship: domain.GoalRequired, Compatibility: ptr(domain.CompatibilityAllowed),
		Route: domain.RouteRemediate, Rationale: "ok",
	}
	rationaleBad := base
	rationaleBad.Rationale = "bad \xff byte"
	if err := rationaleBad.Validate(); !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
		t.Errorf("invalid-utf8 rationale: got %v, want ErrFindingAdjudicationInconsistent", err)
	}
	for name, set := range map[string]func(*domain.FindingAdjudicationEntry){
		"evidence":       func(e *domain.FindingAdjudicationEntry) { e.Evidence = []string{"ok", "bad \xff item"} },
		"cited rules":    func(e *domain.FindingAdjudicationEntry) { e.CitedRules = []string{"bad \xff item"} },
		"assumptions":    func(e *domain.FindingAdjudicationEntry) { e.Assumptions = []string{"bad \xff item"} },
		"alternatives":   func(e *domain.FindingAdjudicationEntry) { e.Alternatives = []string{"bad \xff item"} },
		"open questions": func(e *domain.FindingAdjudicationEntry) { e.OpenQuestions = []string{"bad \xff item"} },
	} {
		listBad := base
		set(&listBad)
		if err := listBad.Validate(); !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
			t.Errorf("invalid-utf8 %s item: got %v, want ErrFindingAdjudicationInconsistent", name, err)
		}
	}
}

func TestAdjudicationAcceptedAndNotAcceptedRepresentation(t *testing.T) {
	t.Parallel()
	engine := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerEngine,
		GoalRelationship: domain.GoalRequired, Compatibility: ptr(domain.CompatibilityAllowed),
		Route: domain.RouteRemediate, Rationale: "x",
	}
	if ok, err := engine.Accepted(domain.DispatchThresholdHigh); err != nil || !ok {
		t.Errorf("engine accepted = (%v, %v), want (true, nil)", ok, err)
	}
	mixed, err := domain.NewEngineModelAdjudicationEntry(
		"mixed", domain.GoalRequired, domain.ConfidenceMedium, "x", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := mixed.Accepted(domain.DispatchThresholdHigh); err != nil || ok {
		t.Errorf("below-threshold engine-model accepted = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := mixed.Accepted(domain.DispatchThresholdMedium); err != nil || !ok {
		t.Errorf("meeting-threshold engine-model accepted = (%v, %v), want (true, nil)", ok, err)
	}

	cases := []struct {
		name       string
		confidence *domain.AdjudicationConfidence
		threshold  domain.DispatchThreshold
		wantOK     bool
		wantErr    error
	}{
		{"absent under high", nil, domain.DispatchThresholdHigh, false, domain.ErrAdjudicationConfidenceMisplaced},
		{"out of scale", ptr(domain.AdjudicationConfidence("elevated")), domain.DispatchThresholdMedium, false, domain.ErrInvalidAdjudicationConfidence},
		{"below threshold", ptr(domain.ConfidenceLow), domain.DispatchThresholdMedium, false, nil},
		{"below high", ptr(domain.ConfidenceMedium), domain.DispatchThresholdHigh, false, nil},
		{"meets medium", ptr(domain.ConfidenceMedium), domain.DispatchThresholdMedium, true, nil},
		{"meets high", ptr(domain.ConfidenceHigh), domain.DispatchThresholdHigh, true, nil},
		{"invalid threshold", ptr(domain.ConfidenceHigh), domain.DispatchThreshold("low"), false, domain.ErrInvalidDispatchThreshold},
		{"zero threshold", ptr(domain.ConfidenceHigh), domain.DispatchThreshold(""), false, domain.ErrInvalidDispatchThreshold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := domain.FindingAdjudicationEntry{
				FindingID: "f", Producer: domain.AdjudicationProducerModel,
				GoalRelationship: domain.GoalContradictory, Route: domain.RouteDecline,
				Rationale: "x", Confidence: tc.confidence,
			}
			ok, err := entry.Accepted(tc.threshold)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || ok != tc.wantOK {
				t.Fatalf("accepted = (%v, %v), want (%v, nil)", ok, err, tc.wantOK)
			}
		})
	}

	modelAllowed := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerModel,
		GoalRelationship: domain.GoalRequired, Compatibility: ptr(domain.CompatibilityAllowed),
		Route: domain.RouteRemediate, Rationale: "x", Confidence: ptr(domain.ConfidenceHigh),
	}
	if ok, err := modelAllowed.Accepted(domain.DispatchThresholdHigh); ok || !errors.Is(err, domain.ErrModelEntryMintsAllowed) {
		t.Errorf("model+allowed accepted = (%v, %v), want (false, ErrModelEntryMintsAllowed)", ok, err)
	}
	forgedEngine := domain.FindingAdjudicationEntry{
		FindingID: "f", Producer: domain.AdjudicationProducerEngine,
		GoalRelationship: domain.GoalAdjacent, Route: domain.RouteDefer, Rationale: "x",
	}
	if ok, err := forgedEngine.Accepted(domain.DispatchThresholdHigh); ok || !errors.Is(err, domain.ErrEngineEntryNonDeterministicRow) {
		t.Errorf("forged engine accepted = (%v, %v), want (false, ErrEngineEntryNonDeterministicRow)", ok, err)
	}

	required := domain.FindingAdjudicationEntry{GoalRelationship: domain.GoalRequired}
	if rep := required.NotAcceptedRepresentation(); rep == nil || *rep != domain.CompatibilityUnknown {
		t.Errorf("required not-accepted representation = %v, want unknown", rep)
	}
	for _, goal := range []domain.GoalRelationship{domain.GoalAdjacent, domain.GoalContradictory, domain.GoalUnclear} {
		nonRequired := domain.FindingAdjudicationEntry{GoalRelationship: goal}
		if rep := nonRequired.NotAcceptedRepresentation(); rep != nil {
			t.Errorf("%s not-accepted representation = %v, want nil", goal, rep)
		}
	}
}

func TestDeriveRemediationSurfaceFailsClosed(t *testing.T) {
	t.Parallel()
	existsBoth := func(string) (bool, bool, error) { return true, true, nil }
	existsNeither := func(string) (bool, bool, error) { return false, false, nil }
	candidateAdded := func(string) (bool, bool, error) { return false, true, nil }

	cases := []struct {
		name     string
		location *domain.FindingLocation
		resolve  func(string) (bool, bool, error)
		wantPath string
	}{
		{"nil location", nil, existsBoth, ""},
		{"absolute path", &domain.FindingLocation{Path: "/etc/passwd"}, existsBoth, ""},
		{"traversal path", &domain.FindingLocation{Path: "a/../b"}, existsBoth, ""},
		{"backslash path", &domain.FindingLocation{Path: "a\\b"}, existsBoth, ""},
		{"control character path", &domain.FindingLocation{Path: "a\x00b"}, existsBoth, ""},
		{"invalid utf8 path", &domain.FindingLocation{Path: "a\xffb"}, existsBoth, ""},
		{"DEL path", &domain.FindingLocation{Path: "a\x7fb"}, existsBoth, ""},
		{"trailing slash path", &domain.FindingLocation{Path: "daemon/"}, existsBoth, ""},
		{"double slash path", &domain.FindingLocation{Path: "daemon//x.go"}, existsBoth, ""},
		{"dot segment path", &domain.FindingLocation{Path: "daemon/./x.go"}, existsBoth, ""},
		{"unresolvable", &domain.FindingLocation{Path: "daemon/x.go"}, existsNeither, ""},
		{"resolves in base and candidate", &domain.FindingLocation{Path: "daemon/x.go"}, existsBoth, "daemon/x.go"},
		{"candidate-added file keeps its route", &domain.FindingLocation{Path: "daemon/new.go"}, candidateAdded, "daemon/new.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.DeriveRemediationSurface(tc.location, tc.resolve)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantPath == "" {
				if got != nil {
					t.Fatalf("got surface %v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("got nil surface, want derived surface")
			}
			var matchedPath string
			compatibility := domain.EngineCompatibility(got, nil, func(_ []string, path string) bool {
				matchedPath = path
				return true
			})
			if compatibility != domain.CompatibilityAllowed || matchedPath != tc.wantPath {
				t.Fatalf("derived surface = (%q, %q), want (%q, %q)",
					compatibility, matchedPath, domain.CompatibilityAllowed, tc.wantPath)
			}
		})
	}

	boom := errors.New("resolve failed")
	if _, err := domain.DeriveRemediationSurface(&domain.FindingLocation{Path: "daemon/x.go"},
		func(string) (bool, bool, error) { return false, false, boom }); !errors.Is(err, boom) {
		t.Fatalf("resolve error = %v, want boom", err)
	}
}

func TestEngineCompatibilityIsSoleAllowedProducer(t *testing.T) {
	t.Parallel()
	declared := []string{"daemon/internal/domain/", "daemon/migrations/"}
	derive := func(path string) *domain.RemediationSurface {
		t.Helper()
		surface, err := domain.DeriveRemediationSurface(
			&domain.FindingLocation{Path: path},
			func(string) (bool, bool, error) { return true, false, nil },
		)
		if err != nil || surface == nil {
			t.Fatalf("derive surface %q = (%v, %v), want non-nil without error", path, surface, err)
		}
		return surface
	}
	match := func(prefixes []string, p string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(p, prefix) {
				return true
			}
		}
		return false
	}

	if got := domain.EngineCompatibility(nil, declared, func([]string, string) bool { return true }); got != domain.CompatibilityUnknown {
		t.Errorf("nil surface = %q, want unknown", got)
	}
	if got := domain.EngineCompatibility(&domain.RemediationSurface{}, declared, func([]string, string) bool { return true }); got != domain.CompatibilityUnknown {
		t.Errorf("zero surface = %q, want unknown", got)
	}
	if got := domain.EngineCompatibility(derive("daemon/internal/domain/x.go"), declared, match); got != domain.CompatibilityAllowed {
		t.Errorf("contained surface = %q, want allowed", got)
	}
	if got := domain.EngineCompatibility(derive("app/x.swift"), declared, match); got != domain.CompatibilityUnknown {
		t.Errorf("out-of-scope surface = %q, want unknown", got)
	}
}

func validAdjudicationFixture(t *testing.T) domain.FindingAdjudication {
	t.Helper()
	return adjudicationFixture(t, "")
}

func adjudicationFixture(
	t *testing.T, decisionSurfaceDigest domain.Digest,
) domain.FindingAdjudication {
	t.Helper()
	engine, err := domain.NewEngineAdjudicationEntry(
		"finding-0001", domain.GoalRequired, ptr(domain.CompatibilityAllowed),
		domain.RouteRemediate, "in declared scope", []string{"declared-path containment"}, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("engine entry: %v", err)
	}
	model, err := domain.NewModelAdjudicationEntry(
		"finding-0002", domain.GoalContradictory, nil, domain.RouteDecline,
		domain.ConfidenceHigh, "contradicts the approved spec",
		[]string{"spec §2"}, []string{"AGENTS.md scope discipline"}, []string{"spec is authoritative"},
		[]string{"defer to a separate work unit"}, []string{"which spec clause governs?"})
	if err != nil {
		t.Fatalf("model entry: %v", err)
	}
	artifact, err := domain.NewFindingAdjudication(
		"run-abc", 2,
		adjDigest("approved-spec"), adjDigest("instruction-snapshot"), adjDigest("resolved-policy"),
		[]domain.FindingAdjudicationEntry{model, engine},
		decisionSurfaceDigest,
		time.Date(2026, 8, 21, 15, 0, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatalf("artifact: %v", err)
	}
	return artifact
}

func successorAdjudicationFixture(t *testing.T) domain.FindingAdjudication {
	t.Helper()
	return successorFromAdjudication(t, validAdjudicationFixture(t), "")
}

func successorFromAdjudication(
	t *testing.T, prior domain.FindingAdjudication, decisionSurfaceDigest domain.Digest,
) domain.FindingAdjudication {
	t.Helper()
	entries := slices.Clone(prior.Entries)
	entries[1].Rationale = "feedback identified the governing exception"
	successor, err := domain.NewSuccessorFindingAdjudication(
		prior,
		domain.AdjudicationFeedback{
			InvocationID: "invocation-discuss-1", ConversationID: "conversation-adjudication-1",
			ThroughSequence: 2, PrefixDigest: adjDigest("conversation-prefix"),
		},
		entries, decisionSurfaceDigest,
		time.Date(2026, 8, 21, 15, 5, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatalf("successor adjudication: %v", err)
	}
	return successor
}

func TestFindingAdjudicationLegacyGoldensDecode(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"finding_adjudication", "finding_adjudication_successor"} {
		body, err := os.ReadFile(filepath.Join("testdata", name+".golden")) //nolint:gosec // fixed test fixture names
		if err != nil {
			t.Fatalf("read %s golden: %v", name, err)
		}
		artifact, err := domain.DecodeFindingAdjudication(body)
		if err != nil {
			t.Fatalf("decode %s golden: %v", name, err)
		}
		if artifact.DecisionSurfaceDigest != "" {
			t.Fatalf("%s decision surface digest = %q, want empty", name, artifact.DecisionSurfaceDigest)
		}
	}
}

func TestFindingAdjudicationCommittedRoundTrip(t *testing.T) {
	t.Parallel()
	decisionSurfaceDigest := adjDigest("decision-surface")
	uncommitted := validAdjudicationFixture(t)
	committed := adjudicationFixture(t, decisionSurfaceDigest)
	if committed.Digest == uncommitted.Digest {
		t.Fatal("committed and uncommitted artifacts share a content digest")
	}
	body, err := committed.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := domain.DecodeFindingAdjudication(body)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.DecisionSurfaceDigest != decisionSurfaceDigest {
		t.Fatalf("decoded decision surface digest = %q, want %q", decoded.DecisionSurfaceDigest, decisionSurfaceDigest)
	}

	malformed := uncommitted
	malformed.DecisionSurfaceDigest = "not-a-digest"
	if err := malformed.Validate(); !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
		t.Fatalf("malformed decision surface digest = %v, want ErrFindingAdjudicationInconsistent", err)
	}
}

func TestFindingAdjudicationSuccessorUsesProspectiveSurface(t *testing.T) {
	t.Parallel()
	decisionSurfaceDigest := adjDigest("decision-surface")
	committedPrior := adjudicationFixture(t, decisionSurfaceDigest)
	uncommittedSuccessor := successorFromAdjudication(t, committedPrior, "")
	if uncommittedSuccessor.DecisionSurfaceDigest != "" {
		t.Fatalf("successor inherited decision surface digest %q", uncommittedSuccessor.DecisionSurfaceDigest)
	}

	committedSuccessor := successorFromAdjudication(t, validAdjudicationFixture(t), decisionSurfaceDigest)
	if committedSuccessor.DecisionSurfaceDigest != decisionSurfaceDigest {
		t.Fatalf("successor decision surface digest = %q, want %q", committedSuccessor.DecisionSurfaceDigest, decisionSurfaceDigest)
	}
}

func TestFindingAdjudicationRoundTripAndDigestStability(t *testing.T) {
	t.Parallel()
	artifact := validAdjudicationFixture(t)

	if artifact.Entries[0].FindingID != "finding-0001" || artifact.Entries[1].FindingID != "finding-0002" {
		t.Fatalf("entries not sorted: %v", artifact.Entries)
	}

	body, err := artifact.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := domain.DecodeFindingAdjudication(body)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	reencoded, err := decoded.Encode()
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	if string(body) != string(reencoded) {
		t.Fatalf("re-encode not deterministic:\n%s\n%s", body, reencoded)
	}
	if decoded.Digest != artifact.Digest {
		t.Fatalf("digest changed across round-trip: %q vs %q", decoded.Digest, artifact.Digest)
	}
	if decoded.Revision != 1 || decoded.PredecessorDigest != nil || decoded.Feedback != nil {
		t.Fatalf("legacy initial normalized to %+v, want revision 1 without provenance", decoded)
	}
	recomputed, err := decoded.ComputeDigest()
	if err != nil {
		t.Fatalf("recompute: %v", err)
	}
	if recomputed != artifact.Digest {
		t.Fatalf("recomputed digest %q, want %q", recomputed, artifact.Digest)
	}
}

func TestFindingAdjudicationSuccessorRoundTrip(t *testing.T) {
	t.Parallel()
	successor := successorAdjudicationFixture(t)
	prior := validAdjudicationFixture(t)
	if successor.Revision != 2 || successor.PredecessorDigest == nil ||
		*successor.PredecessorDigest != prior.Digest || successor.Feedback == nil {
		t.Fatalf("successor provenance = %+v", successor)
	}
	body, err := successor.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := domain.DecodeFindingAdjudication(body)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.Digest != successor.Digest || decoded.Revision != 2 ||
		decoded.PredecessorDigest == nil || *decoded.PredecessorDigest != prior.Digest ||
		decoded.Feedback == nil || *decoded.Feedback != *successor.Feedback {
		t.Fatalf("decoded successor = %+v, want %+v", decoded, successor)
	}
}

func TestFindingAdjudicationRevisionRules(t *testing.T) {
	t.Parallel()
	initial := validAdjudicationFixture(t)
	digest := adjDigest("predecessor")
	feedback := domain.AdjudicationFeedback{
		InvocationID: "invocation-1", ConversationID: "conversation-1",
		ThroughSequence: 1, PrefixDigest: adjDigest("prefix"),
	}
	for _, tc := range []struct {
		name   string
		mutate func(*domain.FindingAdjudication)
	}{
		{"non-positive revision", func(a *domain.FindingAdjudication) { a.Revision = 0 }},
		{"initial predecessor", func(a *domain.FindingAdjudication) { a.PredecessorDigest = &digest }},
		{"initial feedback", func(a *domain.FindingAdjudication) { a.Feedback = &feedback }},
		{"successor missing predecessor", func(a *domain.FindingAdjudication) { a.Revision = 2; a.Feedback = &feedback }},
		{"successor invalid predecessor", func(a *domain.FindingAdjudication) {
			a.Revision = 2
			bad := domain.Digest("not-a-digest")
			a.PredecessorDigest, a.Feedback = &bad, &feedback
		}},
		{"successor missing feedback", func(a *domain.FindingAdjudication) { a.Revision = 2; a.PredecessorDigest = &digest }},
		{"feedback missing invocation", func(a *domain.FindingAdjudication) {
			a.Revision, a.PredecessorDigest = 2, &digest
			bad := feedback
			bad.InvocationID = ""
			a.Feedback = &bad
		}},
		{"feedback missing conversation", func(a *domain.FindingAdjudication) {
			a.Revision, a.PredecessorDigest = 2, &digest
			bad := feedback
			bad.ConversationID = ""
			a.Feedback = &bad
		}},
		{"feedback non-positive sequence", func(a *domain.FindingAdjudication) {
			a.Revision, a.PredecessorDigest = 2, &digest
			bad := feedback
			bad.ThroughSequence = 0
			a.Feedback = &bad
		}},
		{"feedback invalid prefix digest", func(a *domain.FindingAdjudication) {
			a.Revision, a.PredecessorDigest = 2, &digest
			bad := feedback
			bad.PrefixDigest = "invalid"
			a.Feedback = &bad
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact := initial
			tc.mutate(&artifact)
			if err := artifact.Validate(); err == nil {
				t.Fatal("Validate succeeded, want revision-shape rejection")
			}
		})
	}

	changed := slices.Clone(initial.Entries[:1])
	if _, err := domain.NewSuccessorFindingAdjudication(
		initial, feedback, changed, "",
		initial.CreatedAt.Add(time.Minute)); !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
		t.Fatalf("changed finding batch = %v, want ErrFindingAdjudicationInconsistent", err)
	}
}

func TestFindingAdjudicationAuthorizesFinalDisposition(t *testing.T) {
	t.Parallel()
	declined := validAdjudicationFixture(t)
	adjacentEntry, err := domain.NewModelAdjudicationEntry(
		"finding-adjacent", domain.GoalAdjacent, nil, domain.RouteDefer,
		domain.ConfidenceHigh, "adjacent to the approved work unit",
		nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	disputeEntry, err := domain.NewModelAdjudicationEntry(
		"finding-dispute", domain.GoalContradictory, nil, domain.RouteDispute,
		domain.ConfidenceHigh, "requires operator judgment",
		nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	disputed, err := domain.NewFindingAdjudication(
		"run-disputed", 1,
		adjDigest("approved-spec"), adjDigest("instruction-snapshot"), adjDigest("resolved-policy"),
		[]domain.FindingAdjudicationEntry{disputeEntry}, "",

		time.Date(2026, 8, 21, 16, 1, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	deferred, err := domain.NewFindingAdjudication(
		"run-adjacent", 1,
		adjDigest("approved-spec"), adjDigest("instruction-snapshot"), adjDigest("resolved-policy"),
		[]domain.FindingAdjudicationEntry{adjacentEntry}, "",

		time.Date(2026, 8, 21, 16, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name        string
		artifact    domain.FindingAdjudication
		findingID   domain.FindingID
		disposition domain.ReviewDisposition
		wantErr     bool
	}{
		{"contradictory decline", declined, "finding-0002", domain.ReviewDispositionDeclined, false},
		{"contradictory dispute admits decline", disputed, "finding-dispute", domain.ReviewDispositionDeclined, false},
		{"adjacent defer", deferred, "finding-adjacent", domain.ReviewDispositionDeferred, false},
		{"contradictory defer", declined, "finding-0002", domain.ReviewDispositionDeferred, true},
		{"adjacent decline", deferred, "finding-adjacent", domain.ReviewDispositionDeclined, true},
		{"fixed", declined, "finding-0002", domain.ReviewDispositionFixed, true},
		{"invalid disposition", declined, "finding-0002", domain.ReviewDisposition("ignored"), true},
		{"absent finding", declined, "finding-absent", domain.ReviewDispositionDeclined, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.artifact.AuthorizesFinalDisposition(tc.findingID, tc.disposition)
			if tc.wantErr && !errors.Is(err, domain.ErrInvalidDispositionAdjudication) {
				t.Fatalf("authorization = %v, want ErrInvalidDispositionAdjudication", err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("authorization = %v, want nil", err)
			}
		})
	}
	tampered := declined
	tampered.Digest = adjDigest("tampered")
	if err := tampered.AuthorizesFinalDisposition(
		"finding-0002", domain.ReviewDispositionDeclined,
	); !errors.Is(err, domain.ErrFindingAdjudicationDigestMismatch) {
		t.Fatalf("tampered artifact authorization = %v, want digest mismatch", err)
	}
}

func TestFindingAdjudicationGolden(t *testing.T) {
	t.Parallel()
	fixture := validAdjudicationFixture(t)
	body, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("marshal artifact: %v", err)
	}
	golden.Assert(t, "finding_adjudication", append(body, '\n'))
	committedBody, err := json.MarshalIndent(adjudicationFixture(t, adjDigest("decision-surface")), "", "  ")
	if err != nil {
		t.Fatalf("marshal committed artifact: %v", err)
	}
	golden.Assert(t, "finding_adjudication_committed", append(committedBody, '\n'))

	successorBody, err := json.MarshalIndent(successorAdjudicationFixture(t), "", "  ")
	if err != nil {
		t.Fatalf("marshal successor artifact: %v", err)
	}
	golden.Assert(t, "finding_adjudication_successor", append(successorBody, '\n'))
	committedSuccessorBody, err := json.MarshalIndent(
		successorFromAdjudication(t, validAdjudicationFixture(t), adjDigest("decision-surface")), "", "  ",
	)
	if err != nil {
		t.Fatalf("marshal committed successor artifact: %v", err)
	}
	golden.Assert(t, "finding_adjudication_successor_committed", append(committedSuccessorBody, '\n'))

	model := fixture.Entries[1]
	entryBody, err := json.MarshalIndent(model, "", "  ")
	if err != nil {
		t.Fatalf("marshal model entry: %v", err)
	}
	golden.Assert(t, "finding_adjudication_entry_model", append(entryBody, '\n'))

	mixed, err := domain.NewEngineModelAdjudicationEntry(
		"finding-mixed", domain.GoalRequired, domain.ConfidenceMedium,
		"the model judged the finding required and the engine kept remediation in scope",
		[]string{"declared-path containment", "approved spec §2"}, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("mixed entry: %v", err)
	}
	mixedBody, err := json.MarshalIndent(mixed, "", "  ")
	if err != nil {
		t.Fatalf("marshal mixed entry: %v", err)
	}
	golden.Assert(t, "finding_adjudication_entry_engine_model", append(mixedBody, '\n'))
}

func TestFindingAdjudicationDecodeRejects(t *testing.T) {
	t.Parallel()
	artifact := validAdjudicationFixture(t)
	body, err := artifact.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	tampered := artifact
	tampered.Digest = adjDigest("not-the-real-digest")
	tamperedBody, err := json.Marshal(tampered)
	if err != nil {
		t.Fatalf("marshal tampered: %v", err)
	}
	if _, err := domain.DecodeFindingAdjudication(tamperedBody); !errors.Is(err, domain.ErrFindingAdjudicationDigestMismatch) {
		t.Fatalf("tampered digest decode = %v, want ErrFindingAdjudicationDigestMismatch", err)
	}

	for _, tc := range []struct {
		name    string
		mutate  func(*domain.FindingAdjudicationEntry)
		wantErr error
	}{
		{
			name: "pure model mints allowed",
			mutate: func(entry *domain.FindingAdjudicationEntry) {
				entry.Producer = domain.AdjudicationProducerModel
				entry.Confidence = ptr(domain.ConfidenceHigh)
			},
			wantErr: domain.ErrModelEntryMintsAllowed,
		},
		{
			name: "engine-model carries model-only row",
			mutate: func(entry *domain.FindingAdjudicationEntry) {
				entry.Producer = domain.AdjudicationProducerEngineModel
				entry.Compatibility = ptr(domain.CompatibilityUnknown)
				entry.Route = domain.RouteParkUnknown
				entry.Confidence = ptr(domain.ConfidenceHigh)
			},
			wantErr: domain.ErrEngineModelEntryNonRemediationRow,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forged := artifact
			forged.Entries = slices.Clone(artifact.Entries)
			tc.mutate(&forged.Entries[0])
			forged.Digest, err = forged.ComputeDigest()
			if err != nil {
				t.Fatalf("compute forged digest: %v", err)
			}
			forgedBody, err := json.Marshal(forged)
			if err != nil {
				t.Fatalf("marshal forged artifact: %v", err)
			}
			if _, err := domain.DecodeFindingAdjudication(forgedBody); !errors.Is(err, tc.wantErr) {
				t.Fatalf("decode = %v, want %v", err, tc.wantErr)
			}
		})
	}

	if _, err := domain.DecodeFindingAdjudication(append(body, '!')); err == nil {
		t.Fatalf("trailing data: want error, got nil")
	}

	successorBody, err := successorAdjudicationFixture(t).Encode()
	if err != nil {
		t.Fatalf("encode successor: %v", err)
	}
	var successorFields map[string]json.RawMessage
	if err := json.Unmarshal(successorBody, &successorFields); err != nil {
		t.Fatalf("decode successor fields: %v", err)
	}
	var feedbackFields map[string]json.RawMessage
	if err := json.Unmarshal(successorFields["feedback"], &feedbackFields); err != nil {
		t.Fatalf("decode feedback fields: %v", err)
	}
	feedbackFields["unexpected"] = json.RawMessage(`true`)
	successorFields["feedback"], err = json.Marshal(feedbackFields)
	if err != nil {
		t.Fatalf("encode feedback fields: %v", err)
	}
	unknownFeedbackBody, err := json.Marshal(successorFields)
	if err != nil {
		t.Fatalf("encode successor with unknown feedback: %v", err)
	}
	if _, err := domain.DecodeFindingAdjudication(unknownFeedbackBody); err == nil {
		t.Fatal("unknown feedback field: want error, got nil")
	}
}

func TestFindingAdjudicationEncodeEnforcesPersistedBound(t *testing.T) {
	t.Parallel()
	if domain.MaxFindingAdjudicationProposalBytes >= domain.MaxFindingAdjudicationBytes {
		t.Fatalf("proposal bound %d not below persisted bound %d",
			domain.MaxFindingAdjudicationProposalBytes, domain.MaxFindingAdjudicationBytes)
	}

	atBound, wantBody := adjudicationOfBodySize(t, domain.MaxFindingAdjudicationBytes)
	body, err := atBound.Encode()
	if err != nil {
		t.Fatalf("encode at bound: %v", err)
	}
	if !bytes.Equal(body, wantBody) {
		t.Fatal("encode at bound differs from the canonical marshal")
	}
	decoded, err := domain.DecodeFindingAdjudication(body)
	if err != nil {
		t.Fatalf("decode at bound: %v", err)
	}
	if decoded.Digest != atBound.Digest {
		t.Fatalf("decoded digest = %q, want %q", decoded.Digest, atBound.Digest)
	}

	over, overBody := adjudicationOfBodySize(t, domain.MaxFindingAdjudicationBytes+1)
	if _, err := over.Encode(); !errors.Is(err, domain.ErrFindingAdjudicationOversized) {
		t.Fatalf("encode one byte over = %v, want ErrFindingAdjudicationOversized", err)
	}
	if _, err := domain.DecodeFindingAdjudication(overBody); !errors.Is(err, strictjson.ErrLimitExceeded) {
		t.Fatalf("decode one byte over = %v, want ErrLimitExceeded", err)
	}
}

func adjudicationOfBodySize(t *testing.T, size int) (domain.FindingAdjudication, []byte) {
	t.Helper()
	build := func(rationale string) domain.FindingAdjudication {
		entry, err := domain.NewModelAdjudicationEntry(
			"finding-0001", domain.GoalContradictory, nil, domain.RouteDecline,
			domain.ConfidenceHigh, rationale, nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("model entry: %v", err)
		}
		artifact, err := domain.NewFindingAdjudication(
			"run-abc", 2,
			adjDigest("approved-spec"), adjDigest("instruction-snapshot"), adjDigest("resolved-policy"),
			[]domain.FindingAdjudicationEntry{entry}, "",
			time.Date(2026, 8, 21, 15, 0, 0, 0, time.UTC),
		)
		if err != nil {
			t.Fatalf("artifact: %v", err)
		}
		return artifact
	}
	base, err := json.Marshal(build("x"))
	if err != nil {
		t.Fatalf("marshal base: %v", err)
	}
	artifact := build(strings.Repeat("x", 1+size-len(base)))
	body, err := json.Marshal(artifact)
	if err != nil {
		t.Fatalf("marshal padded: %v", err)
	}
	if len(body) != size {
		t.Fatalf("padded body = %d bytes, want %d", len(body), size)
	}
	return artifact, body
}

func TestFindingAdjudicationEntryOffersAlternatives(t *testing.T) {
	decline, err := domain.NewModelAdjudicationEntry(
		"finding-a", domain.GoalContradictory, nil, domain.RouteDecline,
		domain.ConfidenceHigh, "contradicts the approved spec",
		nil, []string{"AGENTS.md"}, nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("decline entry: %v", err)
	}
	wantDecline := []domain.OfferedAlternative{{
		Route: domain.RouteDispute, Consequence: "Park the run: nothing is declined, fixed, or published.",
	}}
	if !slices.Equal(decline.OfferedAlternatives, wantDecline) {
		t.Fatalf("decline offered = %+v, want %+v", decline.OfferedAlternatives, wantDecline)
	}

	dispute, err := domain.NewModelAdjudicationEntry(
		"finding-a", domain.GoalContradictory, nil, domain.RouteDispute,
		domain.ConfidenceHigh, "contradicts the approved spec",
		nil, []string{"AGENTS.md"}, nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("dispute entry: %v", err)
	}
	wantDispute := []domain.OfferedAlternative{{
		Route: domain.RouteDecline, Consequence: "Record the finding as declined: it isn't fixed in this PR.",
	}}
	if !slices.Equal(dispute.OfferedAlternatives, wantDispute) {
		t.Fatalf("dispute offered = %+v, want %+v", dispute.OfferedAlternatives, wantDispute)
	}

	adjacent, err := domain.NewModelAdjudicationEntry(
		"finding-a", domain.GoalAdjacent, nil, domain.RouteDefer,
		domain.ConfidenceHigh, "adjacent to the approved work unit",
		nil, []string{"AGENTS.md"}, nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("adjacent entry: %v", err)
	}
	if adjacent.OfferedAlternatives != nil {
		t.Fatalf("adjacent offered = %+v, want nil", adjacent.OfferedAlternatives)
	}
	engineModel, err := domain.NewEngineModelAdjudicationEntry(
		"finding-a", domain.GoalRequired, domain.ConfidenceHigh,
		"required and allowed", nil, []string{"AGENTS.md"}, nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("engine-model entry: %v", err)
	}
	if engineModel.OfferedAlternatives != nil {
		t.Fatalf("engine-model offered = %+v, want nil", engineModel.OfferedAlternatives)
	}

	forged := decline
	forged.OfferedAlternatives = []domain.OfferedAlternative{{
		Route: domain.RouteDecline, Consequence: "repeats the recommendation",
	}}
	if err := forged.Validate(); !errors.Is(err, domain.ErrDuplicate) {
		t.Fatalf("forged offered Validate = %v, want ErrDuplicate", err)
	}

	authored := decline
	authored.OfferedAlternatives = []domain.OfferedAlternative{{
		Route: domain.RouteDispute, Consequence: "A consequence the derivation never writes.",
	}}
	if err := authored.Validate(); err != nil {
		t.Fatalf("non-derived offered consequence Validate = %v, want it representable", err)
	}
	authored.OfferedAlternatives[0].Consequence = "bad \xff consequence"
	if err := authored.Validate(); !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
		t.Fatalf("invalid-utf8 offered consequence Validate = %v, want ErrFindingAdjudicationInconsistent", err)
	}
}

func TestAdjudicationRouteLabelsNameOutcomes(t *testing.T) {
	for _, route := range domain.AllAdjudicationRoutes {
		label := domain.AdjudicationRouteLabel(route)
		if label == "" || strings.HasPrefix(label, "Park") != route.ParksRun() {
			t.Errorf("route %q label %q, parks run %v", route, label, route.ParksRun())
		}
	}
}

func demotedRemediationFixture(t *testing.T) domain.FindingAdjudicationEntry {
	t.Helper()
	answer, err := domain.NewEngineModelAdjudicationEntry(
		"finding-demoted", domain.GoalRequired, domain.ConfidenceMedium,
		"the finding names a defect the spec's acceptance criteria require fixed",
		[]string{"approved spec §3"}, []string{"AGENTS.md scope discipline"},
		[]string{"the location is the defect site"}, []string{"park as separate work"},
		[]string{"does the fix widen the declared paths?"})
	if err != nil {
		t.Fatalf("engine-model answer: %v", err)
	}
	demoted, err := domain.NewDemotedModelAdjudicationEntry(answer)
	if err != nil {
		t.Fatalf("demote: %v", err)
	}
	return demoted
}

func TestDemotedModelAdjudicationEntryKeepsLean(t *testing.T) {
	t.Parallel()
	demoted := demotedRemediationFixture(t)
	if demoted.Producer != domain.AdjudicationProducerModel || demoted.Route != domain.RouteParkUnknown ||
		demoted.Compatibility == nil || *demoted.Compatibility != domain.CompatibilityUnknown {
		t.Fatalf("demoted row = %s/%v/%s, want model/unknown/park_unknown",
			demoted.Producer, demoted.Compatibility, demoted.Route)
	}
	if demoted.ProposedRoute == nil || *demoted.ProposedRoute != domain.RouteRemediate {
		t.Fatalf("proposed_route = %v, want remediate", demoted.ProposedRoute)
	}
	if *demoted.Confidence != domain.ConfidenceMedium || len(demoted.Alternatives) != 1 ||
		len(demoted.OpenQuestions) != 1 || demoted.Rationale == "" {
		t.Fatalf("demotion dropped the model's reasoning: %+v", demoted)
	}
	if demoted.OfferedAlternatives != nil {
		t.Fatalf("offered_alternatives = %v, want none on the unknown park", demoted.OfferedAlternatives)
	}

	for _, compat := range []domain.ProposedCompatibility{
		domain.ProposedWorkUnitRevision, domain.ProposedSeparateWork, domain.ProposedHumanDecision,
	} {
		route := map[domain.ProposedCompatibility]domain.AdjudicationRoute{
			domain.ProposedWorkUnitRevision: domain.RouteParkRevision,
			domain.ProposedSeparateWork:     domain.RouteParkSeparateWork,
			domain.ProposedHumanDecision:    domain.RouteAttentionHumanDecision,
		}[compat]
		answer, err := domain.NewModelAdjudicationEntry("f", domain.GoalRequired, &compat, route,
			domain.ConfidenceLow, "x", nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("%s answer: %v", compat, err)
		}
		got, err := domain.NewDemotedModelAdjudicationEntry(answer)
		if err != nil || got.ProposedRoute == nil || *got.ProposedRoute != route {
			t.Fatalf("%s demotion = %v, %v; want proposed_route %s", compat, got.ProposedRoute, err, route)
		}
	}

	unknown := domain.ProposedUnknown
	noLean, err := domain.NewModelAdjudicationEntry("f", domain.GoalRequired, &unknown,
		domain.RouteParkUnknown, domain.ConfidenceLow, "x", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("unknown answer: %v", err)
	}
	got, err := domain.NewDemotedModelAdjudicationEntry(noLean)
	if err != nil || got.ProposedRoute != nil {
		t.Fatalf("unknown answer demotion = %v, %v; want no proposed_route", got.ProposedRoute, err)
	}

	adjacent, err := domain.NewModelAdjudicationEntry("f", domain.GoalAdjacent, nil,
		domain.RouteDefer, domain.ConfidenceLow, "x", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("adjacent answer: %v", err)
	}
	if _, err := domain.NewDemotedModelAdjudicationEntry(adjacent); !errors.Is(err, domain.ErrProposedRouteMisplaced) {
		t.Fatalf("adjacent demotion: got %v, want ErrProposedRouteMisplaced", err)
	}
}

func TestAdjudicationEntryRejectsMisplacedProposedRoute(t *testing.T) {
	t.Parallel()
	demoted := demotedRemediationFixture(t)
	for _, tc := range []struct {
		name   string
		mutate func(*domain.FindingAdjudicationEntry)
	}{
		{"park_unknown value", func(e *domain.FindingAdjudicationEntry) { e.ProposedRoute = ptr(domain.RouteParkUnknown) }},
		{"non-required route value", func(e *domain.FindingAdjudicationEntry) { e.ProposedRoute = ptr(domain.RouteDefer) }},
		{"invalid value", func(e *domain.FindingAdjudicationEntry) { e.ProposedRoute = ptr(domain.AdjudicationRoute("ship")) }},
		{"engine-model producer", func(e *domain.FindingAdjudicationEntry) {
			e.Producer = domain.AdjudicationProducerEngineModel
			e.Compatibility = ptr(domain.CompatibilityAllowed)
			e.Route = domain.RouteRemediate
		}},
		{"non-demoted model row", func(e *domain.FindingAdjudicationEntry) {
			e.Compatibility = ptr(domain.CompatibilitySeparateWork)
			e.Route = domain.RouteParkSeparateWork
		}},
		{"human producer", func(e *domain.FindingAdjudicationEntry) {
			human, err := domain.NewHumanAdjudicationEntry(e.FindingID, domain.RouteDecline, "")
			if err != nil {
				t.Fatalf("human entry: %v", err)
			}
			human.ProposedRoute = ptr(domain.RouteRemediate)
			*e = human
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := demoted
			tc.mutate(&entry)
			if err := entry.Validate(); !errors.Is(err, domain.ErrProposedRouteMisplaced) {
				t.Fatalf("got %v, want ErrProposedRouteMisplaced", err)
			}
		})
	}
}

func TestDemotedEntryGoldenAndRoundTrip(t *testing.T) {
	t.Parallel()
	demoted := demotedRemediationFixture(t)
	body, err := json.MarshalIndent(demoted, "", "  ")
	if err != nil {
		t.Fatalf("marshal demoted entry: %v", err)
	}
	golden.Assert(t, "finding_adjudication_entry_model_demoted", append(body, '\n'))

	artifact, err := domain.NewFindingAdjudication("run-abc", 1,
		adjDigest("approved-spec"), adjDigest("instruction-snapshot"), adjDigest("resolved-policy"),
		[]domain.FindingAdjudicationEntry{demoted}, "", time.Date(2026, 10, 18, 15, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("artifact: %v", err)
	}
	encoded, err := artifact.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := domain.DecodeFindingAdjudication(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := decoded.Entries[0].ProposedRoute; got == nil || *got != domain.RouteRemediate {
		t.Fatalf("decoded proposed_route = %v, want remediate", got)
	}
	stripped := strings.Replace(string(encoded), `,"proposed_route":"remediate"`, "", 1)
	if stripped == string(encoded) {
		t.Fatal("encoded artifact does not carry proposed_route")
	}
	if _, err := domain.DecodeFindingAdjudication([]byte(stripped)); !errors.Is(err, domain.ErrFindingAdjudicationDigestMismatch) {
		t.Fatalf("stripped proposed_route: got %v, want ErrFindingAdjudicationDigestMismatch", err)
	}
}

func resignedAdjudication(t *testing.T, artifact domain.FindingAdjudication) domain.FindingAdjudication {
	t.Helper()
	ids := make([]domain.FindingID, 0, len(artifact.Entries))
	for _, entry := range artifact.Entries {
		ids = append(ids, entry.FindingID)
	}
	body, err := json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	artifact.FindingBatchDigest = domain.Digest(contentaddr.Sum(body))
	if artifact.Digest, err = artifact.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	return artifact
}

func TestFindingAdjudicationValidateRejectsResignedForgeries(t *testing.T) {
	t.Parallel()
	valid := validAdjudicationFixture(t)
	if err := resignedAdjudication(t, valid).Validate(); err != nil {
		t.Fatalf("re-signing the valid fixture changed it: %v", err)
	}
	batchForged := valid
	batchForged.FindingBatchDigest = adjDigest("another-batch")
	var err error
	if batchForged.Digest, err = batchForged.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		artifact domain.FindingAdjudication
		want     error
	}{
		{"version-1 encoding", func() domain.FindingAdjudication {
			a := valid
			a.EncodingVersion = 1
			return resignedAdjudication(t, a)
		}(), domain.ErrFindingAdjudicationInconsistent},
		{"batch digest that is not the entries'", batchForged, domain.ErrFindingAdjudicationInconsistent},
		{"no entries", func() domain.FindingAdjudication {
			a := valid
			a.Entries = []domain.FindingAdjudicationEntry{}
			return resignedAdjudication(t, a)
		}(), domain.ErrFindingAdjudicationInconsistent},
		{"entries out of order", func() domain.FindingAdjudication {
			a := valid
			a.Entries = []domain.FindingAdjudicationEntry{valid.Entries[1], valid.Entries[0]}
			return resignedAdjudication(t, a)
		}(), domain.ErrFindingsNotCanonical},
		{"repeated entry", func() domain.FindingAdjudication {
			a := valid
			a.Entries = []domain.FindingAdjudicationEntry{valid.Entries[0], valid.Entries[0]}
			return resignedAdjudication(t, a)
		}(), domain.ErrFindingsNotCanonical},
	} {
		if err := tc.artifact.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: Validate = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestFindingAdjudicationRequiresAUTCInstant(t *testing.T) {
	t.Parallel()
	valid := validAdjudicationFixture(t)
	_, err := domain.NewFindingAdjudication(
		valid.RunID, valid.Round, valid.ApprovedSpecDigest, valid.InstructionSnapshotDigest,
		valid.ResolvedPolicyDigest, valid.Entries, valid.DecisionSurfaceDigest,
		valid.CreatedAt.In(time.FixedZone("x", 3600)),
	)
	if !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("non-UTC createdAt = %v, want ErrTimestampNotUTC", err)
	}
}

func TestSuccessorFindingAdjudicationRequiresCompleteFeedback(t *testing.T) {
	t.Parallel()
	prior := validAdjudicationFixture(t)
	complete := domain.AdjudicationFeedback{
		InvocationID: "invocation-discuss-1", ConversationID: "conversation-adjudication-1",
		ThroughSequence: 2, PrefixDigest: adjDigest("conversation-prefix"),
	}
	for name, tc := range map[string]struct {
		mutate func(*domain.AdjudicationFeedback)
		want   error
	}{
		"no invocation":   {func(f *domain.AdjudicationFeedback) { f.InvocationID = "" }, domain.ErrEmptyID},
		"no conversation": {func(f *domain.AdjudicationFeedback) { f.ConversationID = "" }, domain.ErrEmptyID},
		"sequence zero":   {func(f *domain.AdjudicationFeedback) { f.ThroughSequence = 0 }, domain.ErrNonPositiveSeq},
		"bad prefix":      {func(f *domain.AdjudicationFeedback) { f.PrefixDigest = "sha256:short" }, domain.ErrFindingAdjudicationInconsistent},
	} {
		feedback := complete
		tc.mutate(&feedback)
		if _, err := domain.NewSuccessorFindingAdjudication(prior, feedback, prior.Entries, "", prior.CreatedAt); !errors.Is(err, tc.want) {
			t.Errorf("%s: NewSuccessorFindingAdjudication = %v, want %v", name, err, tc.want)
		}
	}
}

func TestDecodeFindingAdjudicationRefusesExplicitZeroRevisionFields(t *testing.T) {
	t.Parallel()
	legacy, err := validAdjudicationFixture(t).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(legacy, []byte(`"revision"`)) {
		t.Fatalf("revision-1 encoding carries revision fields: %s", legacy)
	}
	if _, err := domain.DecodeFindingAdjudication(legacy); err != nil {
		t.Fatalf("legacy body with absent revision fields: %v", err)
	}
	for _, field := range []string{`"revision":0,`, `"predecessor_digest":null,`} {
		body := bytes.Replace(legacy, []byte(`"run_id"`), []byte(field+`"run_id"`), 1)
		if _, err := domain.DecodeFindingAdjudication(body); !errors.Is(err, domain.ErrFindingAdjudicationInconsistent) {
			t.Errorf("legacy body with %s: decode = %v, want ErrFindingAdjudicationInconsistent", field, err)
		}
	}
}

func TestDecodeFindingAdjudicationRefusesInvalidUTF8(t *testing.T) {
	t.Parallel()
	body, err := validAdjudicationFixture(t).Encode()
	if err != nil {
		t.Fatal(err)
	}
	invalid := bytes.Replace(body, []byte("in declared scope"), []byte("in declared \xffscope"), 1)
	if bytes.Equal(invalid, body) {
		t.Fatal("fixture rationale not found in the encoded body")
	}
	if _, err := domain.DecodeFindingAdjudication(invalid); !errors.Is(err, strictjson.ErrInvalidUTF8) {
		t.Fatalf("invalid UTF-8 body: decode = %v, want strictjson.ErrInvalidUTF8", err)
	}
}
