package domain_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestImageRefRefusesAnUppercaseDigest(t *testing.T) {
	ref := domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:ABABABABABABABABABABABABABABABABABABABABABABABABABABABABABABABAB")

	if err := ref.Validate(); !errors.Is(err, domain.ErrImageNotDigestPinned) {
		t.Fatalf("Validate = %v, want %v", err, domain.ErrImageNotDigestPinned)
	}
}

func TestAdmissionDetachesTheAgentBindingsEgressAllowlist(t *testing.T) {
	in := codexInstructionInput(t)
	binding := agentBinding()
	binding.EffectiveEgress = []string{"api.openai.com", "chatgpt.com"}
	in.AgentBinding = &binding

	a := mustAdmission(t, in)
	binding.EffectiveEgress[0] = "evil.example"

	if got := a.AgentBinding.EffectiveEgress; !slices.Equal(got, []string{"api.openai.com", "chatgpt.com"}) {
		t.Fatalf("admitted egress = %v after the caller edited its slice", got)
	}
	if err := a.Validate(); err != nil {
		t.Fatalf("Validate after the caller edited its slice = %v", err)
	}
}

func TestUnboundBackendConfigurationNeverAdmits(t *testing.T) {
	in := admissionInput()
	in.BackendConfigurationDigest = domain.UnboundBackendConfigurationDigest
	if _, err := domain.NewExecutionAdmission(in); !errors.Is(err, domain.ErrConformanceConfigurationUnbound) {
		t.Fatalf("NewExecutionAdmission = %v, want %v", err, domain.ErrConformanceConfigurationUnbound)
	}

	for _, digest := range []domain.Digest{domain.UnboundBackendConfigurationDigest, "sha256:short"} {
		decoded := mustAdmission(t, admissionInput())
		decoded.BackendConfigurationDigest = digest
		if err := decoded.Validate(); !errors.Is(err, domain.ErrConformanceConfigurationUnbound) {
			t.Errorf("Validate of a row bound to %q = %v, want %v", digest, err, domain.ErrConformanceConfigurationUnbound)
		}
	}
}

func TestAdmissionIDIgnoresCapabilityOrder(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	shuffled := a
	shuffled.Capabilities = domain.CapabilitySnapshot{
		domain.CapPostExitExport, domain.CapDetachableWorkspace, domain.CapPostExitExport,
	}

	if id := mustComputeDigest(t, shuffled.ComputeID); id != a.ID {
		t.Fatalf("ComputeID of a shuffled snapshot = %s, want %s", id, a.ID)
	}
}

func TestAgentBoundAdmissionWithABackendConfigurationCarriesTheV4Label(t *testing.T) {
	in := codexInstructionInput(t)
	binding := agentBinding()
	in.AgentBinding = &binding

	if got := mustAdmission(t, in).ID; got != executionRulesV4ID {
		t.Fatalf("ID = %s, want %s, the v4 label over v3", got, executionRulesV4ID)
	}
}

func TestAdmissionNamingSettingsRevisionsCarriesTheV7LabelOverHydration(t *testing.T) {
	in := admissionInput()
	in.WorkspaceHydration = domain.WorkspaceHydrationNone
	in.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}

	if got := mustAdmission(t, in).ID; got != executionRulesV7ID {
		t.Fatalf("ID = %s, want %s, the v7 label over v6", got, executionRulesV7ID)
	}
}

func TestAdmissionNamingItsHostCarriesTheV9LabelOverARecipeBinding(t *testing.T) {
	in := admissionInput()
	in.RecipeBinding = new(admissionRecipeBinding())
	in.ExecutionHostID = "mac-studio"

	if got := mustAdmission(t, in).ID; got != executionRulesV9ID {
		t.Fatalf("ID = %s, want %s, the v9 label over v8", got, executionRulesV9ID)
	}
}

const (
	executionRulesV4ID domain.Digest = "sha256:f206bc1bdd9363cda1e3bf83177931f8da4ebd66f812f9f8ea591ea6defc53d6"
	executionRulesV7ID domain.Digest = "sha256:d38b0a1464761096f0ef15aed42c4943a71c408365746904b2dbc4b40902ad1a"
	executionRulesV9ID domain.Digest = "sha256:5e37ca7613dd7bf039e4c11b00dfddadf78a7d67ca382f4b8b94419c5d07c89a"
)

func TestNewExecutionExportNormalizesTimeAndDetachesTheEvidenceDigest(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	in := exportInput(a)
	evidence := domain.Digest("sha256:evidence")
	in.EvidenceManifestDigest = &evidence
	in.RecordedAt = in.RecordedAt.In(time.FixedZone("UTC+2", 2*60*60))

	x, err := domain.NewExecutionExport(in)
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	evidence = "sha256:edited"

	if x.RecordedAt.Location() != time.UTC || !x.RecordedAt.Equal(in.RecordedAt) {
		t.Fatalf("RecordedAt = %v, want the same instant in UTC", x.RecordedAt)
	}
	if *x.EvidenceManifestDigest != "sha256:evidence" {
		t.Fatalf("EvidenceManifestDigest = %s after the caller edited its value", *x.EvidenceManifestDigest)
	}
}

func TestExecutionExportRefusesANonUTCRecordedAt(t *testing.T) {
	x, err := domain.NewExecutionExport(exportInput(mustAdmission(t, admissionInput())))
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	x.RecordedAt = x.RecordedAt.In(time.FixedZone("UTC+2", 2*60*60))

	if err := x.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("Validate = %v, want %v", err, domain.ErrTimestampNotUTC)
	}
}

func TestCurrentImportStartForAnotherInvocationIsRefused(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	marker := domain.CurrentImportStart{InvocationID: "inv-other", AdmissionID: a.ID}

	if err := domain.ValidateCurrentImportStartBinding(a, marker); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("ValidateCurrentImportStartBinding = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestExecutionOutcomeBindingRefusesAForeignOrEarlierOutcome(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	valid := domain.ExecutionOutcome{
		InvocationID: a.InvocationID, AdmissionID: a.ID, Status: domain.ExecutionOutcomeCanceled,
		RecordedAt: a.AdmittedAt.Add(time.Minute),
	}
	if err := domain.ValidateOutcomeBinding(a, valid); err != nil {
		t.Fatalf("ValidateOutcomeBinding of a bound outcome = %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*domain.ExecutionOutcome)
		want error
	}{
		{"another invocation", func(x *domain.ExecutionOutcome) { x.InvocationID = "inv-other" }, domain.ErrParentKeyMismatch},
		{"another admission", func(x *domain.ExecutionOutcome) {
			x.AdmissionID = "sha256:9999999999999999999999999999999999999999999999999999999999999999"
		}, domain.ErrParentKeyMismatch},
		{"recorded before admission", func(x *domain.ExecutionOutcome) {
			x.RecordedAt = a.AdmittedAt.Add(-time.Second)
		}, domain.ErrTimestampOutOfOrder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := valid
			tc.edit(&x)
			if err := domain.ValidateOutcomeBinding(a, x); !errors.Is(err, tc.want) {
				t.Fatalf("ValidateOutcomeBinding = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLostOutcomeCarriesNoSummary(t *testing.T) {
	x := domain.ExecutionOutcome{
		InvocationID: "inv-1", AdmissionID: "sha256:9999999999999999999999999999999999999999999999999999999999999999",
		Status: domain.ExecutionOutcomeLost, Summary: "the host went away",
		RecordedAt: time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC),
	}

	if err := x.Validate(); !errors.Is(err, domain.ErrOutcomeInconsistent) {
		t.Fatalf("Validate = %v, want %v", err, domain.ErrOutcomeInconsistent)
	}
}
