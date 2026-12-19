package domain_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

const testSessionID = "0f6b2c1e-8a4d-4f7b-9c3e-5d2a1b0c9e8f"

type sessionFixture struct {
	invocation domain.InvocationID
	adapter    domain.AdapterFragment
	launch     domain.LaunchSpec
	route      domain.RouteFragment
	model      string
	effort     string
	identity   domain.AuthIdentityID
	enrollment domain.ClientEnrollmentID
	generation int
	costOwner  string
}

func sessionFixtureOf(t *testing.T) sessionFixture {
	t.Helper()
	adapter := adapterFragment(t)
	adapter.LaunchCapabilities = domain.NewLaunchCapabilitySet(
		append(adapter.LaunchCapabilities, domain.LaunchCapExactResume)...)
	adapter.Digest = mustComputeDigest(t, adapter.ComputeDigest)
	launch := launchSpec(t)
	launch.Stage, launch.Writer = domain.StageNameImplementation, true
	launch.OutputContract, launch.AuxiliaryInference = "implementation/v1", domain.AuxiliaryObserved
	launch.Digest = mustComputeDigest(t, launch.ComputeDigest)
	return sessionFixture{
		invocation: "inv-1", adapter: adapter, launch: launch, route: routeFragment(t),
		model: "gpt-5.6-sol", effort: "xhigh",
		identity: "auth-1", enrollment: "enroll-1", generation: 1, costOwner: "owner-1",
	}
}

func (f sessionFixture) side(t *testing.T) domain.SessionSide {
	t.Helper()
	selection := domain.AgentSelection{
		EncodingVersion: domain.AgentSelectionEncodingVersion,
		EnrollmentID:    f.enrollment, ModelID: f.model, Effort: f.effort, AdapterDigest: f.adapter.Digest,
	}
	selection.Digest = mustComputeDigest(t, selection.ComputeDigest)
	treatment, err := domain.SelectionTreatmentDigest(f.route, f.adapter, f.launch.Digest, selection)
	if err != nil {
		t.Fatal(err)
	}
	model, nativeEffort := selection.LaunchValues(f.adapter.ClientKind)
	in := vendorInstructionInput(t, f.adapter.Vendor)
	in.InvocationID, in.AuthIdentityID = f.invocation, &f.identity
	in.Backend, in.EgressProfile = string(domain.BackendCordonedHostProcess), domain.EgressHostOpen
	in.Capabilities = nil
	in.AgentBinding = &domain.AdmissionAgentBinding{
		AgentDigest: selection.Digest, LaunchDigest: f.launch.Digest, TreatmentDigest: treatment,
		LineupRevision: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		EnrollmentID:   f.enrollment, EnrollmentGeneration: f.generation,
		StoreManifestDigest: new(manifestDigest), EffectiveEgress: f.route.InferenceAuthorities,
		RouteModelID: model, NativeEffort: nativeEffort,
		SelectionDigest: selection.Digest, SelectionModelID: selection.ModelID, SelectionEffort: selection.Effort,
		HarnessClient: f.adapter.ClientKind,
		LineageGroup:  domain.LineageGroupOf(f.adapter.ClientKind, selection.ModelID),
		CostOwner:     f.costOwner,
	}
	return domain.SessionSide{
		Admission: mustAdmission(t, in), Selection: selection, Adapter: f.adapter, Launch: f.launch, Route: &f.route,
	}
}

func resumeProof(t *testing.T, side domain.SessionSide) domain.AdapterConformance {
	t.Helper()
	proof, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: side.Adapter.Digest, RunnerClass: domain.BackendCordonedHostProcess,
		Launch: &side.Launch.Stage, Outcome: domain.ConformancePassed,
		ProvedCapabilities: domain.LaunchCapabilitiesProvableUnder(
			domain.BackendCordonedHostProcess, side.Adapter.LaunchCapabilities),
		ProvedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func compareInput(
	t *testing.T, predecessor, successor domain.SessionSide, contract domain.SessionContract,
) domain.SessionComparisonInput {
	t.Helper()
	proof := resumeProof(t, successor)
	return domain.SessionComparisonInput{
		Predecessor: predecessor, Successor: successor,
		PredecessorContract: &contract, SuccessorContract: contract, ResumeProof: &proof,
	}
}

func decideSession(
	t *testing.T, in domain.SessionComparisonInput, state domain.SessionState,
) domain.SessionContinuation {
	t.Helper()
	comparison, err := domain.CompareSessions(in)
	if err != nil {
		t.Fatalf("CompareSessions: %v", err)
	}
	if !comparison.NeedsState() {
		state = ""
	}
	got, err := comparison.Decide(testSessionID, state)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	return got
}

func TestSessionContinuationGolden(t *testing.T) {
	t.Parallel()
	fixture := sessionFixtureOf(t)
	contract := domain.SessionContract{Format: "rollout/v1", Bound: domain.AllSessionFacts}
	match := compareInput(t, fixture.side(t), fixture.side(t), contract)
	fixture.invocation = "inv-2"
	fixture.adapter.AdapterBuild = "codex_proto_v2@build-1"
	fixture.adapter.Digest = mustComputeDigest(t, fixture.adapter.ComputeDigest)
	other := match
	other.Successor = fixture.side(t)
	for name, in := range map[string]domain.SessionComparisonInput{
		"session_continuation":                 match,
		"session_continuation_adapter_differs": other,
	} {
		body, err := json.MarshalIndent(decideSession(t, in, domain.SessionStateValid), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, name, append(body, '\n'))
	}
}

func TestCompareSessionsByFact(t *testing.T) {
	t.Parallel()
	reseal := func(t *testing.T, f *sessionFixture) {
		f.adapter.Digest = mustComputeDigest(t, f.adapter.ComputeDigest)
		f.launch.Digest = mustComputeDigest(t, f.launch.ComputeDigest)
		f.route.Digest = mustComputeDigest(t, f.route.ComputeDigest)
	}
	for name, test := range map[string]struct {
		change func(*sessionFixture)
		bound  []domain.SessionFact
		want   domain.SessionReason
	}{
		"adapter build": {
			change: func(f *sessionFixture) { f.adapter.AdapterBuild = "codex_proto_v2@build-1" },
			want:   domain.SessionReasonAdapterDiffers,
		},
		"another provider's adapter": {
			change: func(f *sessionFixture) {
				f.adapter.ClientKind, f.adapter.Vendor = domain.HarnessClientClaudeCode, domain.AgentVendorClaude
				f.route.ServiceOperator, f.model = "anthropic", "claude-opus-5-5"
			},
			want: domain.SessionReasonAdapterDiffers,
		},
		"launch": {
			change: func(f *sessionFixture) { f.launch.OutputContract = "implementation/v2" },
			want:   domain.SessionReasonLaunchDiffers,
		},
		"route": {
			change: func(f *sessionFixture) { f.route.Protocol = "responses" },
			bound:  []domain.SessionFact{domain.SessionFactRoute}, want: domain.SessionReasonRouteDiffers,
		},
		"model": {
			change: func(f *sessionFixture) { f.model = "gpt-5.6-terra" },
			bound:  []domain.SessionFact{domain.SessionFactModel}, want: domain.SessionReasonModelDiffers,
		},
		"effort": {
			change: func(f *sessionFixture) { f.effort = "high" },
			bound:  []domain.SessionFact{domain.SessionFactEffort}, want: domain.SessionReasonEffortDiffers,
		},
		"another identity at the same provider": {
			change: func(f *sessionFixture) { f.identity, f.enrollment = "auth-2", "enroll-2" },
			bound:  []domain.SessionFact{domain.SessionFactIdentity}, want: domain.SessionReasonIdentityDiffers,
		},
		"credential generation": {
			change: func(f *sessionFixture) { f.generation = 2 },
			bound:  []domain.SessionFact{domain.SessionFactCredential}, want: domain.SessionReasonCredentialDiffers,
		},
		"another enrollment's same generation": {
			change: func(f *sessionFixture) { f.enrollment = "enroll-2" },
			bound:  []domain.SessionFact{domain.SessionFactCredential}, want: domain.SessionReasonCredentialDiffers,
		},
		"cost owner": {
			change: func(f *sessionFixture) { f.costOwner = "owner-2" },
			bound:  domain.AllSessionFacts, want: domain.SessionReasonProvenMatch,
		},
		"route billing and terms": {
			change: func(f *sessionFixture) { f.route.BillingMode, f.route.TermsBasisDate = "metered", "2026-09-01" },
			bound:  domain.AllSessionFacts, want: domain.SessionReasonProvenMatch,
		},
		"CLI version the adapter gives the same format": {
			change: func(f *sessionFixture) { f.adapter.HarnessBuild = "codex-cli 0.30.0" },
			bound:  domain.AllSessionFacts, want: domain.SessionReasonProvenMatch,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := sessionFixtureOf(t)
			predecessor := fixture.side(t)
			test.change(&fixture)
			reseal(t, &fixture)
			successor := fixture.side(t)
			got := decideSession(t, compareInput(t, predecessor, successor,
				domain.SessionContract{Format: "rollout/v1", Bound: test.bound}), domain.SessionStateValid)
			if got.Reason != test.want {
				t.Errorf("reason = %q, want %q", got.Reason, test.want)
			}
			if test.want == domain.SessionReasonProvenMatch || len(test.bound) == 0 {
				return
			}
			unbound := decideSession(t, compareInput(t, predecessor, successor,
				domain.SessionContract{Format: "rollout/v1"}), domain.SessionStateValid)
			if unbound.Reason != domain.SessionReasonProvenMatch {
				t.Errorf("reason while unbound = %q, want %q", unbound.Reason, domain.SessionReasonProvenMatch)
			}
		})
	}
}

func TestCompareSessionsByFormatAndEvidence(t *testing.T) {
	t.Parallel()
	side := sessionFixtureOf(t).side(t)
	routeless := side
	routeless.Route = nil
	routeBound := domain.SessionContract{Format: "rollout/v1", Bound: []domain.SessionFact{domain.SessionFactRoute}}
	for name, test := range map[string]struct {
		mutate func(*domain.SessionComparisonInput)
		want   domain.SessionReason
	}{
		"format": {func(in *domain.SessionComparisonInput) {
			in.SuccessorContract.Format = "rollout/v2"
		}, domain.SessionReasonSessionFormatDiffers},
		"bound facts": {func(in *domain.SessionComparisonInput) {
			in.SuccessorContract.Bound = nil
		}, domain.SessionReasonSessionFormatDiffers},
		"one side lacks a bound fact": {func(in *domain.SessionComparisonInput) {
			in.Predecessor = routeless
		}, domain.SessionReasonBoundEvidenceMissing},
		"both sides lack a bound fact": {func(in *domain.SessionComparisonInput) {
			in.Predecessor, in.Successor = routeless, routeless
		}, domain.SessionReasonBoundEvidenceMissing},
		"both sides lack an unbound fact": {func(in *domain.SessionComparisonInput) {
			in.Predecessor, in.Successor = routeless, routeless
			in.PredecessorContract, in.SuccessorContract = &domain.SessionContract{Format: "rollout/v1"},
				domain.SessionContract{Format: "rollout/v1"}
		}, domain.SessionReasonProvenMatch},
	} {
		in := compareInput(t, side, side, routeBound)
		test.mutate(&in)
		if got := decideSession(t, in, domain.SessionStateValid); got.Reason != test.want {
			t.Errorf("%s: reason = %q, want %q", name, got.Reason, test.want)
		}
	}
}

func TestCompareSessionsNeedsAdapterProof(t *testing.T) {
	t.Parallel()
	fixture := sessionFixtureOf(t)
	side := fixture.side(t)
	fixture.adapter = adapterFragment(t)
	undeclared := fixture.side(t)
	review := domain.StageNameReview
	for name, mutate := range map[string]func(*domain.SessionComparisonInput){
		"no row": func(in *domain.SessionComparisonInput) { in.ResumeProof = nil },
		"an adapter that declares no exact resume": func(in *domain.SessionComparisonInput) {
			in.Predecessor, in.Successor = undeclared, undeclared
			in.ResumeProof.AdapterDigest = undeclared.Adapter.Digest
		},
		"a row that proved no exact resume": func(in *domain.SessionComparisonInput) {
			in.ResumeProof.ProvedCapabilities = domain.LaunchCapabilitiesProvableUnder(
				domain.BackendCordonedHostProcess, undeclared.Adapter.LaunchCapabilities)
		},
		"another build's row": func(in *domain.SessionComparisonInput) {
			in.ResumeProof.AdapterDigest = undeclared.Adapter.Digest
		},
		"another launch's row": func(in *domain.SessionComparisonInput) { in.ResumeProof.Launch = &review },
		"a failed row": func(in *domain.SessionComparisonInput) {
			in.ResumeProof.Outcome, in.ResumeProof.ProvedCapabilities = domain.ConformanceFailed, nil
		},
	} {
		in := compareInput(t, side, side, domain.SessionContract{Format: "rollout/v1"})
		mutate(&in)
		got := decideSession(t, in, domain.SessionStateValid)
		if got.Reason != domain.SessionReasonAdapterProofMissing ||
			got.Outcome != domain.SessionFreshInvocationRequired {
			t.Errorf("%s: %q because %q, want a fresh invocation for lack of proof", name, got.Outcome, got.Reason)
		}
	}
}

func TestDecideSessionByState(t *testing.T) {
	t.Parallel()
	fixture := sessionFixtureOf(t)
	predecessor := fixture.side(t)
	sameRun := compareInput(t, predecessor, predecessor, domain.SessionContract{Format: "rollout/v1"})
	fixture.invocation = "inv-2"
	otherRun := compareInput(t, predecessor, fixture.side(t), domain.SessionContract{Format: "rollout/v1"})
	fixture.invocation, fixture.model = "inv-1", "gpt-5.6-terra"
	otherSelection := compareInput(t, predecessor, fixture.side(t), domain.SessionContract{Format: "rollout/v1"})
	for _, test := range []struct {
		state   domain.SessionState
		in      domain.SessionComparisonInput
		outcome domain.SessionOutcome
	}{
		{domain.SessionStateValid, sameRun, domain.SessionResumeCompatible},
		{domain.SessionStateMissing, sameRun, domain.SessionInvalidMissingState},
		{domain.SessionStateCorrupt, sameRun, domain.SessionInvalidCorruptState},
		{domain.SessionStateValid, otherRun, domain.SessionResumeCompatible},
		{domain.SessionStateMissing, otherRun, domain.SessionFreshInvocationRequired},
		{domain.SessionStateCorrupt, otherSelection, domain.SessionFreshInvocationRequired},
	} {
		if got := decideSession(t, test.in, test.state); got.Outcome != test.outcome {
			t.Errorf("%s state: outcome = %q, want %q", test.state, got.Outcome, test.outcome)
		}
	}
	comparison, err := domain.CompareSessions(sameRun)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := comparison.Decide(testSessionID, ""); !errors.Is(err, domain.ErrInvalidSessionContinuation) {
		t.Errorf("Decide without a state = %v, want %v", err, domain.ErrInvalidSessionContinuation)
	}
}

func TestSessionSideRefusesUnadmittedFacts(t *testing.T) {
	t.Parallel()
	fixture := sessionFixtureOf(t)
	side := fixture.side(t)
	fixture.model = "gpt-5.6-terra"
	otherModel := fixture.side(t)
	fixture = sessionFixtureOf(t)
	fixture.adapter.HarnessBuild = "codex-cli 0.30.0"
	fixture.adapter.Digest = mustComputeDigest(t, fixture.adapter.ComputeDigest)
	fixture.launch.OutputContract = "implementation/v2"
	fixture.launch.Digest = mustComputeDigest(t, fixture.launch.ComputeDigest)
	fixture.route.Protocol = "responses"
	fixture.route.Digest = mustComputeDigest(t, fixture.route.ComputeDigest)
	for name, mutate := range map[string]func(*domain.SessionSide){
		"selection": func(s *domain.SessionSide) { s.Selection = otherModel.Selection },
		"adapter":   func(s *domain.SessionSide) { s.Adapter = fixture.adapter },
		"launch":    func(s *domain.SessionSide) { s.Launch = fixture.launch },
		"route":     func(s *domain.SessionSide) { s.Route = &fixture.route },
		"no binding": func(s *domain.SessionSide) {
			in := vendorInstructionInput(t, s.Adapter.Vendor)
			s.Admission = mustAdmission(t, in)
		},
	} {
		changed := side
		changed.Route = nil
		mutate(&changed)
		in := compareInput(t, side, side, domain.SessionContract{Format: "rollout/v1"})
		in.Predecessor = changed
		if _, err := domain.CompareSessions(in); !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
			t.Errorf("%s: CompareSessions = %v, want %v", name, err, domain.ErrAdmissionDerivationMismatch)
		}
	}
}

func TestSessionContinuationRefusesInconsistentEvidence(t *testing.T) {
	t.Parallel()
	side := sessionFixtureOf(t).side(t)
	valid := decideSession(t, compareInput(t, side, side,
		domain.SessionContract{Format: "rollout/v1"}), domain.SessionStateValid)
	other := otherSelectionDigest
	for name, mutate := range map[string]func(*domain.SessionContinuation){
		"encoding version":       func(c *domain.SessionContinuation) { c.EncodingVersion++ },
		"no predecessor":         func(c *domain.SessionContinuation) { c.PredecessorInvocationID = "" },
		"selection name":         func(c *domain.SessionContinuation) { c.SelectionDigest = "sol" },
		"match without a digest": func(c *domain.SessionContinuation) { c.PredecessorDigest = nil },
		"match on unequal facts": func(c *domain.SessionContinuation) { c.SuccessorDigest = &other },
		"match without a session": func(c *domain.SessionContinuation) {
			c.SessionID = ""
		},
		"session path":                    func(c *domain.SessionContinuation) { c.SessionID = "../other" },
		"session that reads as an option": func(c *domain.SessionContinuation) { c.SessionID = "--continue" },
		"outcome the reason doesn't give": func(c *domain.SessionContinuation) {
			c.Reason = domain.SessionReasonAdapterProofMissing
		},
		"difference with equal digests": func(c *domain.SessionContinuation) {
			c.Outcome, c.Reason = domain.SessionFreshInvocationRequired, domain.SessionReasonModelDiffers
		},
		"another model under one selection": func(c *domain.SessionContinuation) {
			c.SuccessorDigest = &other
			c.Outcome, c.Reason = domain.SessionFreshInvocationRequired, domain.SessionReasonModelDiffers
		},
		"another adapter under one selection": func(c *domain.SessionContinuation) {
			c.PredecessorDigest = nil
			c.Outcome, c.Reason = domain.SessionFreshInvocationRequired, domain.SessionReasonAdapterDiffers
		},
		"missing evidence with both digests": func(c *domain.SessionContinuation) {
			c.Outcome, c.Reason = domain.SessionFreshInvocationRequired, domain.SessionReasonBoundEvidenceMissing
		},
		"another invocation's invalid state": func(c *domain.SessionContinuation) {
			c.PredecessorInvocationID = "inv-0"
			c.Outcome, c.Reason = domain.SessionInvalidMissingState, domain.SessionReasonPredecessorMissing
		},
		"unknown reason": func(c *domain.SessionContinuation) { c.Reason = "trusted" },
	} {
		changed := valid
		mutate(&changed)
		if err := changed.Validate(); !errors.Is(err, domain.ErrInvalidSessionContinuation) {
			t.Errorf("%s: Validate = %v, want %v", name, err, domain.ErrInvalidSessionContinuation)
		}
	}
}
