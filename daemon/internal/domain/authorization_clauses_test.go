package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestCandidateFindingRefusesACategoryOnEveryNonControlPlaneClass(t *testing.T) {
	category := domain.ControlPlaneWorkflowConfiguration
	for _, class := range []domain.CandidateFindingClass{
		domain.FindingClassImportIntegrity, domain.FindingClassRepoChangePolicy, domain.FindingClassSecret,
	} {
		finding := domain.CandidateFinding{
			Class: class, Category: &category, Origin: domain.FindingOriginImport,
			Kind: "k", Disposition: domain.DispositionBlocking,
		}
		if err := finding.Validate(); !errors.Is(err, domain.ErrCategoryInconsistent) {
			t.Errorf("%s finding with a category: %v, want ErrCategoryInconsistent", class, err)
		}
	}
}

func TestEvidenceSnapshotDigestBindsArtifactOrderAndCompleteness(t *testing.T) {
	first := domain.Artifact{
		ID: "artifact-1", Type: domain.ArtifactKindEvidence, Digest: "sha256:blob-1",
		Provenance: domain.Provenance{ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "inv-1"},
	}
	second := first
	second.ID, second.Digest = "artifact-2", "sha256:blob-2"
	digest := func(artifacts ...domain.Artifact) domain.Digest {
		t.Helper()
		got, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := digest(first, second)
	if digest(second, first) == base {
		t.Error("snapshot digest ignores artifact order")
	}
	if digest(first) == base {
		t.Error("snapshot digest ignores a missing artifact")
	}
	if digest(first, second, first) == base {
		t.Error("snapshot digest ignores an added artifact")
	}
}
