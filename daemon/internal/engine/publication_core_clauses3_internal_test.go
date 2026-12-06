package engine

import (
	"reflect"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestVerificationCandidateFindingsAddNothingBeyondTheVerifierFields(t *testing.T) {
	t.Parallel()
	in := []verify.Finding{
		{Path: "ci/verify.sh", Kind: verify.FindingRecipeDivergence, Detail: "recipe differs from the approved one"},
		{PathHex: "ff2e796d6c", Kind: verify.FindingVerificationControlPath, Detail: "verification_control_path"},
	}
	category := domain.ControlPlaneVerificationRecipes
	want := make([]domain.CandidateFinding, 0, len(in))
	for _, finding := range in {
		want = append(want, domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: &category,
			Origin: domain.FindingOriginVerification, Kind: string(finding.Kind),
			Path: finding.Path, PathHex: finding.PathHex, Detail: finding.Detail,
			Disposition: domain.DispositionBlocking,
		})
	}
	got := verificationCandidateFindings(in)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projection = %#v, want each verifier finding's path, kind, and detail and nothing more: %#v", got, want)
	}
	for _, finding := range got {
		if err := finding.Validate(); err != nil {
			t.Fatalf("projected finding %#v invalid: %v", finding, err)
		}
	}
}
