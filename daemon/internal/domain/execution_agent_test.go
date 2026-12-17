package domain_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func adapterConformanceRecord(t *testing.T) domain.AdapterConformance {
	t.Helper()
	adapter := adapterFragment(t)
	record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: adapter.Digest,
		RunnerClass:   domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:       domain.ConformancePassed,
		ProvedCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
			domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
			domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract,
			domain.LaunchCapAuxiliaryInferenceControl,
		),
		ProvedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func cordonedAdapterConformanceRecord(t *testing.T, launch domain.StageName) domain.AdapterConformance {
	t.Helper()
	record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: adapterFragment(t).Digest,
		RunnerClass:   domain.BackendCordonedHostProcess,
		Launch:        &launch,
		Outcome:       domain.ConformancePassed,
		ProvedCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
			domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
			domain.LaunchCapContextSeverance, domain.LaunchCapAuxiliaryInferenceControl,
		),
		ProvedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestAdapterConformanceValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.AdapterConformance)
		wantErr error
	}{
		{"valid", func(*domain.AdapterConformance) {}, nil},
		{"digest is a name", func(c *domain.AdapterConformance) { c.AdapterDigest = "codex_proto_v1" }, domain.ErrInvalidDigest},
		{"unknown outcome", func(c *domain.AdapterConformance) { c.Outcome = "mostly" }, domain.ErrInvalidConformanceOutcome},
		{"unknown capability", func(c *domain.AdapterConformance) {
			c.ProvedCapabilities = domain.LaunchCapabilitySet{"telepathy"}
		}, domain.ErrInvalidLaunchCapability},
		{
			"capabilities on a failed pass",
			func(c *domain.AdapterConformance) { c.Outcome = domain.ConformanceFailed },
			domain.ErrConformanceCapabilitiesWithoutPass,
		},
		{"no proved_at", func(c *domain.AdapterConformance) { c.ProvedAt = time.Time{} }, domain.ErrMissingTimestamp},
		{"no runner class", func(c *domain.AdapterConformance) { c.RunnerClass = "" }, domain.ErrInvalidRunnerBackendClass},
		{"a class that is not a proof class", func(c *domain.AdapterConformance) {
			c.RunnerClass = domain.BackendUncordonedSimulatorHostProcess
		}, domain.ErrInvalidRunnerBackendClass},
		{"a warded record that names a launch", func(c *domain.AdapterConformance) {
			launch := domain.StageNameImplementation
			c.Launch = &launch
		}, domain.ErrAdapterConformanceLaunch},
		{"a cordoned record", func(c *domain.AdapterConformance) {
			*c = cordonedAdapterConformanceRecord(t, domain.StageNameImplementation)
		}, nil},
		{"a cordoned record that names no launch", func(c *domain.AdapterConformance) {
			*c = cordonedAdapterConformanceRecord(t, domain.StageNameImplementation)
			c.Launch = nil
		}, domain.ErrAdapterConformanceLaunch},
		{"a cordoned record for a stage with no launch", func(c *domain.AdapterConformance) {
			*c = cordonedAdapterConformanceRecord(t, domain.StageNameImplementation)
			launch := domain.StageNameVerification
			c.Launch = &launch
		}, domain.ErrAdapterConformanceLaunch},
		{"a cordoned record that claims the store contract", func(c *domain.AdapterConformance) {
			*c = cordonedAdapterConformanceRecord(t, domain.StageNameImplementation)
			c.ProvedCapabilities = domain.NewLaunchCapabilitySet(
				append(c.ProvedCapabilities, domain.LaunchCapRouteStoreContract)...)
		}, domain.ErrAdapterConformanceLaunch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := adapterConformanceRecord(t)
			tc.mutate(&record)
			if err := record.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateAdapterLaunchCoverage(t *testing.T) {
	const (
		ward      = domain.BackendFreshVMReadOnlyVolumeHandoff
		cordoned  = domain.BackendCordonedHostProcess
		simulator = domain.BackendUncordonedSimulatorHostProcess
	)
	warded := adapterConformanceRecord(t)
	adapter := adapterFragment(t)
	launch := launchSpec(t)
	otherBuild := adapterFragment(t)
	otherBuild.HarnessBuild = "codex-cli 0.30.0"
	otherDigest, err := otherBuild.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	narrow := warded
	narrow.ProvedCapabilities = domain.NewLaunchCapabilitySet(
		domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
	)
	superseded := warded
	superseded.Outcome = domain.ConformanceSuperseded
	superseded.ProvedCapabilities = nil
	review := cordonedAdapterConformanceRecord(t, domain.StageNameReview)
	cases := []struct {
		name    string
		record  domain.AdapterConformance
		digest  domain.Digest
		class   domain.RunnerBackendClass
		covered bool
	}{
		{"a warded launch on a warded record", warded, adapter.Digest, ward, true},
		{"capabilities beyond the proved set", narrow, adapter.Digest, ward, false},
		{"record for another build", warded, otherDigest, ward, false},
		{"superseded record", superseded, adapter.Digest, ward, false},
		{"a cordoned launch on a warded record", warded, adapter.Digest, cordoned, false},
		{"an uncordoned launch on a warded record", warded, adapter.Digest, simulator, false},
		{"a cordoned launch on its cordoned record", review, adapter.Digest, cordoned, true},
		{"an uncordoned launch on the cordoned record", review, adapter.Digest, simulator, true},
		{
			"a cordoned record that names another launch",
			cordonedAdapterConformanceRecord(t, domain.StageNameImplementation), adapter.Digest, cordoned, false,
		},
		{"a warded launch on a cordoned record", review, adapter.Digest, ward, false},
		{"a class with no agent launch", warded, adapter.Digest, domain.BackendCredentialFreeHostVerification, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := domain.ValidateAdapterLaunchCoverage(tc.record, tc.digest, tc.class, launch)
			if tc.covered && err != nil {
				t.Fatalf("covered launch = %v", err)
			}
			if !tc.covered && !errors.Is(err, domain.ErrLaunchCapabilityUnproved) {
				t.Fatalf("uncovered launch = %v, want %v", err, domain.ErrLaunchCapabilityUnproved)
			}
		})
	}
}

func agentBinding() domain.AdmissionAgentBinding {
	return domain.AdmissionAgentBinding{
		AgentDigest:          "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LaunchDigest:         "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		TreatmentDigest:      "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		PricingRevision:      "pricing-2026-01",
		LineupRevision:       "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		EnrollmentID:         "enroll-1",
		EnrollmentGeneration: 1,
		StoreManifestDigest:  new(manifestDigest),
		EffectiveEgress:      []string{"chatgpt.com"},
	}
}

func codexInstructionInput(t *testing.T) domain.ExecutionAdmissionInput {
	t.Helper()
	return vendorInstructionInput(t, domain.AgentVendorCodex)
}

func vendorInstructionInput(t *testing.T, vendor domain.AgentVendor) domain.ExecutionAdmissionInput {
	t.Helper()
	in := admissionInput()
	snapshot := *in.StageInputs
	snapshot.VendorInstructions = &domain.VendorInstructionSnapshot{
		Vendor:   vendor,
		Delivery: domain.VendorInstructionDeliveryAppendFile,
	}
	id, err := snapshot.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	snapshot.ID = id
	if err := snapshot.Validate(); err != nil {
		t.Fatal(err)
	}
	in.StageInputs = &snapshot
	return in
}

func TestAdmissionAgentBindingValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*domain.AdmissionAgentBinding)
		wantErr error
	}{
		{"valid", func(*domain.AdmissionAgentBinding) {}, nil},
		{"agent digest is a name", func(b *domain.AdmissionAgentBinding) { b.AgentDigest = "sol-via-codex" }, domain.ErrInvalidDigest},
		{"treatment digest is a name", func(b *domain.AdmissionAgentBinding) { b.TreatmentDigest = "treatment-a" }, domain.ErrInvalidDigest},
		{"no pricing revision", func(b *domain.AdmissionAgentBinding) { b.PricingRevision = "" }, domain.ErrEmptyField},
		{"no enrollment", func(b *domain.AdmissionAgentBinding) { b.EnrollmentID = "" }, domain.ErrEmptyID},
		{"zero generation", func(b *domain.AdmissionAgentBinding) { b.EnrollmentGeneration = 0 }, domain.ErrNonPositive},
		{"cli-held volume and no digest", func(b *domain.AdmissionAgentBinding) {
			b.StoreManifestDigest, b.AuthStoreVolume = nil, "agy-store"
		}, nil},
		{
			"a digest and a volume", func(b *domain.AdmissionAgentBinding) { b.AuthStoreVolume = "agy-store" },
			domain.ErrInvalidAdmissionStoreBinding,
		},
		{
			"neither a digest nor a volume", func(b *domain.AdmissionAgentBinding) { b.StoreManifestDigest = nil },
			domain.ErrInvalidAdmissionStoreBinding,
		},
		{
			"store digest is a name", func(b *domain.AdmissionAgentBinding) { b.StoreManifestDigest = new(domain.Digest("store-a")) },
			domain.ErrInvalidDigest,
		},
		{"no egress", func(b *domain.AdmissionAgentBinding) { b.EffectiveEgress = nil }, domain.ErrEmptyField},
		{"empty authority", func(b *domain.AdmissionAgentBinding) { b.EffectiveEgress = []string{""} }, domain.ErrEmptyField},
		{"unsorted egress", func(b *domain.AdmissionAgentBinding) {
			b.EffectiveEgress = []string{"chatgpt.com", "auth.openai.com"}
		}, domain.ErrKeysNotCanonical},
		{"explicit model and effort", func(b *domain.AdmissionAgentBinding) {
			b.RouteModelID, b.RequestedEffort, b.NativeEffort = "claude-opus-5-5", domain.EffortMax, "max"
		}, nil},
		{"requested effort without native", func(b *domain.AdmissionAgentBinding) {
			b.RequestedEffort = domain.EffortMax
		}, domain.ErrEmptyField},
		{"native effort without requested", func(b *domain.AdmissionAgentBinding) {
			b.NativeEffort = "max"
		}, domain.ErrEmptyField},
		{"unknown requested effort", func(b *domain.AdmissionAgentBinding) {
			b.RequestedEffort, b.NativeEffort = "xhigh", "xhigh"
		}, domain.ErrInvalidEffortLevel},
		{"harness_default recorded as a sent effort", func(b *domain.AdmissionAgentBinding) {
			b.RequestedEffort, b.NativeEffort = domain.EffortHarnessDefault, "high"
		}, domain.ErrInvalidEffortLevel},
		{"lineup source", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource = domain.AgentSelectionSourceLineup
		}, nil},
		{"lineup source with a record", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource, b.SelectionRecordID = domain.AgentSelectionSourceLineup, manifestDigest
		}, domain.ErrAgentSelectionInconsistent},
		{"task-line source", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource, b.SelectionRecordID = domain.AgentSelectionSourceTaskLine, manifestDigest
		}, nil},
		{"task-line source without a record", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource = domain.AgentSelectionSourceTaskLine
		}, domain.ErrInvalidDigest},
		{"card source", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource, b.SelectionRecordID = domain.AgentSelectionSourceCard, manifestDigest
		}, nil},
		{"card source with a malformed record", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource, b.SelectionRecordID = domain.AgentSelectionSourceCard, "card-1"
		}, domain.ErrInvalidDigest},
		{"record without a source", func(b *domain.AdmissionAgentBinding) {
			b.SelectionRecordID = manifestDigest
		}, domain.ErrAgentSelectionInconsistent},
		{"unknown source", func(b *domain.AdmissionAgentBinding) {
			b.SelectionSource = "intake"
		}, domain.ErrInvalidAgentSelectionSource},
		{"a whole selection", func(b *domain.AdmissionAgentBinding) {
			b.SelectionDigest, b.SelectionModelID, b.SelectionEffort = otherSelectionDigest, "gpt-5.6-sol", "xhigh"
		}, nil},
		{"a selection digest alone", func(b *domain.AdmissionAgentBinding) {
			b.SelectionDigest = manifestDigest
		}, domain.ErrAgentSelectionInconsistent},
		{"a selection with no effort", func(b *domain.AdmissionAgentBinding) {
			b.SelectionDigest, b.SelectionModelID = manifestDigest, "gpt-5.6-sol"
		}, domain.ErrAgentSelectionInconsistent},
		{"a selection model and effort with no digest", func(b *domain.AdmissionAgentBinding) {
			b.SelectionModelID, b.SelectionEffort = "gpt-5.6-sol", "xhigh"
		}, domain.ErrAgentSelectionInconsistent},
		{"a selection digest that is a name", func(b *domain.AdmissionAgentBinding) {
			b.SelectionDigest, b.SelectionModelID, b.SelectionEffort = "sol-xhigh", "gpt-5.6-sol", "xhigh"
		}, domain.ErrInvalidDigest},
		{"admitted under a selection", func(b *domain.AdmissionAgentBinding) {
			selectionAdmitted(b)
		}, nil},
		{"admitted under a selection with a pricing revision", func(b *domain.AdmissionAgentBinding) {
			selectionAdmitted(b)
			b.PricingRevision = "pricing-2026-01"
		}, domain.ErrSelectionBindingInconsistent},
		{"admitted under a selection with a requested effort", func(b *domain.AdmissionAgentBinding) {
			selectionAdmitted(b)
			b.RequestedEffort = domain.EffortMax
		}, domain.ErrSelectionBindingInconsistent},
		{"admitted under a selection at harness_default", func(b *domain.AdmissionAgentBinding) {
			selectionAdmitted(b)
			b.NativeEffort = ""
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding := agentBinding()
			tc.mutate(&binding)
			if err := binding.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

const otherSelectionDigest domain.Digest = "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func selectionAdmitted(b *domain.AdmissionAgentBinding) {
	b.SelectionDigest, b.SelectionModelID, b.SelectionEffort = manifestDigest, "gpt-5.6-sol", "xhigh"
	b.AgentDigest = manifestDigest
	b.PricingRevision = ""
	b.RouteModelID, b.NativeEffort = "gpt-5.6-sol", "xhigh"
}

func TestAdmissionAgentEncoding(t *testing.T) {
	legacy := mustAdmission(t, admissionInput())

	bound := codexInstructionInput(t)
	binding := agentBinding()
	bound.AgentBinding = &binding
	v4 := mustAdmission(t, bound)

	if v4.ID == legacy.ID {
		t.Fatal("agent binding did not change the admission identity")
	}
	if err := v4.Validate(); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(v4)
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.ExecutionAdmission
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded v4 admission: %v", err)
	}
	if decoded.AgentBinding == nil || decoded.AgentBinding.AgentDigest != binding.AgentDigest {
		t.Fatalf("round-trip lost the binding: %+v", decoded.AgentBinding)
	}

	legacyBody, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var legacyDecoded domain.ExecutionAdmission
	if err := json.Unmarshal(legacyBody, &legacyDecoded); err != nil {
		t.Fatal(err)
	}
	if err := legacyDecoded.Validate(); err != nil {
		t.Fatalf("legacy admission: %v", err)
	}
	if legacyDecoded.ID != legacy.ID {
		t.Fatal("legacy identity moved")
	}

	shuffled := codexInstructionInput(t)
	shuffledBinding := agentBinding()
	shuffledBinding.EffectiveEgress = []string{"chatgpt.com", "chatgpt.com"}
	shuffled.AgentBinding = &shuffledBinding
	again := mustAdmission(t, shuffled)
	if again.ID != v4.ID {
		t.Fatalf("canonicalized replay diverged: %s vs %s", again.ID, v4.ID)
	}
}

func TestAdmissionAgentBindingCrossChecks(t *testing.T) {
	t.Run("agent binding requires instruction provenance", func(t *testing.T) {
		for name, mutate := range map[string]func(*domain.ExecutionAdmissionInput){
			"nil stage inputs": func(in *domain.ExecutionAdmissionInput) {
				in.StageInputs = nil
			},
			"nil vendor instructions": func(*domain.ExecutionAdmissionInput) {},
		} {
			t.Run(name, func(t *testing.T) {
				in := admissionInput()
				binding := agentBinding()
				in.AgentBinding = &binding
				mutate(&in)
				if _, err := domain.NewExecutionAdmission(in); !errors.Is(err, domain.ErrAdmissionInconsistent) {
					t.Fatalf("NewExecutionAdmission = %v, want %v", err, domain.ErrAdmissionInconsistent)
				}
			})
		}
	})
	t.Run("agent binding requires an identity", func(t *testing.T) {
		in := admissionInput()
		binding := agentBinding()
		in.AgentBinding = &binding
		in.AuthIdentityID = nil
		in.EgressProfile = domain.EgressCleanVerification
		if _, err := domain.NewExecutionAdmission(in); !errors.Is(err, domain.ErrAuthIdentityInconsistent) {
			t.Fatalf("NewExecutionAdmission = %v, want %v", err, domain.ErrAuthIdentityInconsistent)
		}
	})
}

func selectionClosure(t *testing.T) (
	domain.ExecutionAdmission, domain.AgentSelection, domain.AdapterFragment, domain.RouteFragment,
	domain.LaunchSpec, domain.ClientEnrollment, domain.EnrollmentGeneration, domain.AuthIdentity,
) {
	t.Helper()
	return closureOf(t, selectionInput(t), generation())
}

func cliHeldClosure(t *testing.T, signedIn domain.ExecutionHostID) (
	domain.ExecutionAdmission, domain.AgentSelection, domain.AdapterFragment, domain.RouteFragment,
	domain.LaunchSpec, domain.ClientEnrollment, domain.EnrollmentGeneration, domain.AuthIdentity,
) {
	t.Helper()
	resolution := selectionInput(t)
	resolution.Enrollment, resolution.Identity.Provider = cliHeldEnrollment(), domain.AuthProviderGoogle
	resolution.Names.Model, resolution.Names.Effort = "gemini-4-neon-high", "high"
	resolution.Adapter.ClientKind, resolution.Adapter.Vendor = domain.HarnessClientAntigravityCLI, domain.AgentVendorAntigravity
	resolution.Adapter.SendableEfforts = domain.AntigravityCLISendableEfforts()
	resolution.Adapter.Digest = mustComputeDigest(t, resolution.Adapter.ComputeDigest)
	entry := generation()
	entry.StoreManifestDigest, entry.TokenExpiry, entry.ExecutionHostID = nil, nil, signedIn
	return closureOf(t, resolution, entry)
}

func closureOf(
	t *testing.T, resolution domain.AgentSelectionInput, generationEntry domain.EnrollmentGeneration,
) (
	domain.ExecutionAdmission, domain.AgentSelection, domain.AdapterFragment, domain.RouteFragment,
	domain.LaunchSpec, domain.ClientEnrollment, domain.EnrollmentGeneration, domain.AuthIdentity,
) {
	t.Helper()
	resolution.Catalog = nil
	route := routeFragment(t)
	selection, err := domain.ResolveAgentSelection(resolution)
	if err != nil {
		t.Fatal(err)
	}
	manifest, volume, err := domain.AdmissionStoreBinding(resolution.Enrollment.AuthMethod, generationEntry)
	if err != nil {
		t.Fatal(err)
	}
	launch := launchSpec(t)
	launch.AuxiliaryInference = domain.AuxiliaryObserved
	launch.Digest = mustComputeDigest(t, launch.ComputeDigest)
	treatment, err := domain.SelectionTreatmentDigest(route, resolution.Adapter, launch.Digest, selection)
	if err != nil {
		t.Fatal(err)
	}
	model, nativeEffort := selection.LaunchValues(resolution.Adapter.ClientKind)
	in := vendorInstructionInput(t, resolution.Adapter.Vendor)
	identity := domain.AuthIdentityID(resolution.Enrollment.AuthIdentityID)
	in.AuthIdentityID = &identity
	in.CredentialMode = resolution.Enrollment.CredentialMode
	in.AgentBinding = &domain.AdmissionAgentBinding{
		AgentDigest: selection.Digest, LaunchDigest: launch.Digest, TreatmentDigest: treatment,
		LineupRevision:       "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		EnrollmentID:         resolution.Enrollment.ID,
		EnrollmentGeneration: generationEntry.Ordinal,
		StoreManifestDigest:  manifest, AuthStoreVolume: volume,
		EffectiveEgress: route.InferenceAuthorities,
		RouteModelID:    model, NativeEffort: nativeEffort,
		SelectionDigest: selection.Digest, SelectionModelID: selection.ModelID, SelectionEffort: selection.Effort,
		HarnessClient: resolution.Adapter.ClientKind,
		LineageGroup:  domain.LineageGroupOf(resolution.Adapter.ClientKind, selection.ModelID),
		CostOwner:     resolution.Identity.CostOwner,
	}
	return mustAdmission(t, in), selection, resolution.Adapter, route, launch,
		resolution.Enrollment, generationEntry, resolution.Identity
}

func TestValidateAdmissionSelectionDerivations(t *testing.T) {
	admission, selection, adapter, route, launch, enrollment, generationEntry, identity := selectionClosure(t)
	if err := domain.ValidateAdmissionSelectionDerivations(
		admission, selection, adapter, route, launch, domain.StageNameReview,
		enrollment, generationEntry, identity); err != nil {
		t.Fatalf("coherent closure = %v", err)
	}
	if got := admission.AgentBinding.LineageGroup; got != domain.LineageGroupOpenAI {
		t.Fatalf("derived lineage group %q, want %q", got, domain.LineageGroupOpenAI)
	}

	cases := []struct {
		name   string
		mutate func(*domain.AdmissionAgentBinding, *domain.ClientEnrollment, *domain.EnrollmentGeneration)
	}{
		{"agent digest names an agent", func(b *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			b.AgentDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			b.PricingRevision, b.RequestedEffort = "pricing-2026-01", domain.EffortMax
		}},
		{"treatment of another model", func(b *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			b.TreatmentDigest = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		}},
		{"launch passes another model", func(b *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			b.RouteModelID = "gpt-5.7"
		}},
		{"guessed lineage group", func(b *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			b.LineageGroup = domain.LineageGroupAnthropic
		}},
		{"egress outside the route", func(b *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			b.EffectiveEgress = []string{"api.example.com"}
		}},
		{"identity disagrees with the enrollment", func(_ *domain.AdmissionAgentBinding, e *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			e.AuthIdentityID = "auth-2"
		}},
		{"generation ordinal disagrees with the binding", func(_ *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, g *domain.EnrollmentGeneration) {
			g.Ordinal = 2
		}},
		{"store manifest disagrees with the generation", func(b *domain.AdmissionAgentBinding, _ *domain.ClientEnrollment, _ *domain.EnrollmentGeneration) {
			b.StoreManifestDigest = new(otherSelectionDigest)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			admission, selection, adapter, route, launch, enrollment, generationEntry, identity := selectionClosure(t)
			tc.mutate(admission.AgentBinding, &enrollment, &generationEntry)
			admission.ID = mustComputeDigest(t, admission.ComputeID)
			err := domain.ValidateAdmissionSelectionDerivations(
				admission, selection, adapter, route, launch, domain.StageNameReview,
				enrollment, generationEntry, identity)
			if !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
				t.Fatalf("ValidateAdmissionSelectionDerivations = %v, want a derivation mismatch", err)
			}
		})
	}
}

func TestAdmissionDerivationsRefuseAnotherHostsSignIn(t *testing.T) {
	for _, tc := range []struct {
		signedIn, host domain.ExecutionHostID
		want           error
	}{
		{"studio", "studio", nil},
		{domain.DaemonHostID, "", nil},
		{domain.DaemonHostID, "studio", domain.ErrAdmissionDerivationMismatch},
		{"studio", "", domain.ErrAdmissionDerivationMismatch},
		{"", "", domain.ErrGenerationHostInconsistent},
	} {
		admission, selection, adapter, route, launch, enrollment, generationEntry, identity := cliHeldClosure(t, tc.signedIn)
		admission.ExecutionHostID = tc.host
		if tc.host != "" {
			admission.Backend = string(domain.BackendCordonedHostProcess)
			admission.Capabilities, admission.EgressProfile = domain.CordonedCapabilities(), domain.EgressHostOpen
		}
		admission.ID = mustComputeDigest(t, admission.ComputeID)
		if err := domain.ValidateAdmissionSelectionDerivations(
			admission, selection, adapter, route, launch, domain.StageNameReview,
			enrollment, generationEntry, identity); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("host %q's sign-in run on %q = %v, want %v", tc.signedIn, tc.host, err, tc.want)
		}
	}
}

func TestCheckAdmissionStoreBinding(t *testing.T) {
	digested := generation()
	cliHeld := generation()
	cliHeld.AuthStoreVolume, cliHeld.StoreManifestDigest, cliHeld.TokenExpiry = "agy-store", nil, nil
	withStore := func(digest *domain.Digest, volume string) domain.AdmissionAgentBinding {
		b := agentBinding()
		b.StoreManifestDigest, b.AuthStoreVolume = digest, volume
		return b
	}
	cases := []struct {
		name       string
		binding    domain.AdmissionAgentBinding
		method     domain.AuthMethod
		generation domain.EnrollmentGeneration
		wantErr    error
	}{
		{"digested binding", withStore(new(manifestDigest), ""), domain.AuthMethodOAuth, digested, nil},
		{
			"digested binding with a volume", withStore(new(manifestDigest), digested.AuthStoreVolume),
			domain.AuthMethodOAuth, digested, domain.ErrAdmissionDerivationMismatch,
		},
		{
			"digested binding without a digest", withStore(nil, ""),
			domain.AuthMethodSetupToken, digested, domain.ErrAdmissionDerivationMismatch,
		},
		{
			"digested binding with another digest", withStore(new(otherSelectionDigest), ""),
			domain.AuthMethodOAuth, digested, domain.ErrAdmissionDerivationMismatch,
		},
		{
			"digested generation without a digest", withStore(new(manifestDigest), ""),
			domain.AuthMethodOAuth, cliHeld, domain.ErrGenerationUndigested,
		},
		{"cli-held binding", withStore(nil, "agy-store"), domain.AuthMethodCLIHeld, cliHeld, nil},
		{
			"cli-held binding with a digest", withStore(new(manifestDigest), "agy-store"),
			domain.AuthMethodCLIHeld, cliHeld, domain.ErrAdmissionDerivationMismatch,
		},
		{
			"cli-held binding naming another volume", withStore(nil, "other-store"),
			domain.AuthMethodCLIHeld, cliHeld, domain.ErrAdmissionDerivationMismatch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := domain.CheckAdmissionStoreBinding(tc.binding, tc.method, tc.generation)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CheckAdmissionStoreBinding = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
