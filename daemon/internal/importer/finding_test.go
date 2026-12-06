package importer

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestFindingKindValid(t *testing.T) {
	t.Parallel()
	for _, k := range AllFindingKinds {
		if !k.valid() {
			t.Errorf("registered kind %q reported invalid", k)
		}
	}
	for _, k := range []FindingKind{"", "bogus"} {
		if k.valid() {
			t.Errorf("kind %q reported valid", k)
		}
	}
}

func TestFindingKindBlocking(t *testing.T) {
	t.Parallel()
	want := map[FindingKind]bool{
		FindingNonRegularChange:        true,
		FindingInvalidPathEntry:        true,
		FindingBlobOmitted:             true,
		FindingAutomationControlPath:   false,
		FindingReviewerInstructionPath: false,
		FindingGitMetadataPath:         false,
		FindingVerificationRecipePath:  false,
		FindingPromptsPolicyPath:       false,
		FindingEgressTrustPath:         false,
		FindingMaterialityRulesPath:    false,
		FindingAllowlistViolation:      false,
		FindingSizeViolation:           false,
		FindingPathCollision:           false,
		FindingSecret:                  false,
		FindingSecretScanSkipped:       false,
		FindingCommitPlanSecret:        true,
	}
	if len(want) != len(AllFindingKinds) {
		t.Fatalf("blocking table lists %d kinds, registry has %d", len(want), len(AllFindingKinds))
	}
	for _, k := range AllFindingKinds {
		got, ok := want[k]
		if !ok {
			t.Errorf("kind %q missing from the blocking table", k)
			continue
		}
		if k.blocksCommit() != got {
			t.Errorf("blocksCommit(%q) = %v, want %v", k, k.blocksCommit(), got)
		}
	}
	if FindingKind("").blocksCommit() {
		t.Error("invalid zero kind must not block (it never occurs); it must also not panic")
	}
}

func TestFindingProfileValid(t *testing.T) {
	t.Parallel()
	for _, p := range AllFindingProfiles {
		if !p.valid() {
			t.Errorf("registered profile %q reported invalid", p)
		}
	}
	if FindingProfile("").valid() {
		t.Error("the zero value must be invalid")
	}
	if FindingProfile("bogus").valid() {
		t.Error("unknown profile reported valid")
	}
}

func TestFindingFatalPublishStrict(t *testing.T) {
	t.Parallel()
	strict := FindingProfilePublishStrict
	for _, k := range AllFindingKinds {
		want := k != FindingReviewerInstructionPath
		if (Finding{Kind: k}).Fatal(&strict, "") != want {
			t.Errorf("Fatal(%q, publish-strict) = %v, want %v", k, !want, want)
		}
		if (Finding{Kind: k}).Fatal(nil, "") != want {
			t.Errorf("Fatal(%q, nil) = %v, want %v (nil is the strict default)", k, !want, want)
		}
	}
	bogus := FindingProfile("bogus")
	if !(Finding{Kind: FindingAllowlistViolation}).Fatal(&bogus, "") ||
		!(Finding{Kind: FindingAutomationControlPath}).Fatal(&bogus, domain.AutomationChangesAdvisory) {
		t.Error("an unknown profile must treat every finding as fatal, under every stance")
	}
}

func TestFindingFatalSpecification(t *testing.T) {
	t.Parallel()
	want := map[FindingKind]bool{
		FindingNonRegularChange:        true,
		FindingInvalidPathEntry:        true,
		FindingBlobOmitted:             true,
		FindingCommitPlanSecret:        true,
		FindingSecret:                  true,
		FindingAutomationControlPath:   true,
		FindingReviewerInstructionPath: true,
		FindingVerificationRecipePath:  true,
		FindingPromptsPolicyPath:       true,
		FindingEgressTrustPath:         true,
		FindingMaterialityRulesPath:    true,
		FindingGitMetadataPath:         true,
		FindingAllowlistViolation:      false,
		FindingSizeViolation:           false,
		FindingPathCollision:           false,
		FindingSecretScanSkipped:       false,
	}
	if len(want) != len(AllFindingKinds) {
		t.Fatalf("fatality table lists %d kinds, registry has %d", len(want), len(AllFindingKinds))
	}
	spec := FindingProfileSpecification
	for _, k := range AllFindingKinds {
		got, ok := want[k]
		if !ok {
			t.Errorf("kind %q missing from the specification fatality table", k)
			continue
		}
		if fatal := (Finding{Kind: k}).Fatal(&spec, ""); fatal != got {
			t.Errorf("Fatal(%q, specification) = %v, want %v", k, fatal, got)
		}
	}
	if !(Finding{Kind: FindingKind("")}).Fatal(&spec, "") {
		t.Error("invalid zero kind must be fatal under any profile")
	}
	for _, k := range AllFindingKinds {
		if k.blocksCommit() && !(Finding{Kind: k}).Fatal(&spec, "") {
			t.Errorf("commit-blocking kind %q tolerated under specification", k)
		}
	}
}
