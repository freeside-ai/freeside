package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestIntakeSubjectBindingRenameEquivalence(t *testing.T) {
	t.Parallel()

	validDigest := domain.Digest(contentaddr.Sum([]byte("resolved-policy")))
	otherDigest := domain.Digest(contentaddr.Sum([]byte("other-policy")))

	projectIDs := []domain.ProjectID{"", "proj-1"}
	runIDs := []domain.RunID{"", "run-spec-1"}
	workUnitSel := []int{0, 1, 2}
	policyArtifactIDs := []domain.ArtifactID{"", "policy-art-1"}
	policyArtifactDigests := []domain.Digest{validDigest, otherDigest, "not-a-digest", ""}
	resolvedPolicyDigests := []domain.Digest{validDigest, "not-a-digest", ""}
	sources := []domain.SpecificationSource{
		{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 42, IssueNumber: 7},
		},
		{Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: "spec-1"},
		{Kind: "bogus"},
	}

	workUnitFor := func(sel int, runID domain.RunID) domain.WorkUnitID {
		switch sel {
		case 0:
			return domain.WorkUnitIDForRun(runID)
		case 1:
			return "workunit-foreign"
		default:
			return ""
		}
	}

	corpus := 0
	for _, projectID := range projectIDs {
		for _, runID := range runIDs {
			for _, wuSel := range workUnitSel {
				for _, policyArtifactID := range policyArtifactIDs {
					for _, paDigest := range policyArtifactDigests {
						for _, rpDigest := range resolvedPolicyDigests {
							for i := range sources {
								workUnitID := workUnitFor(wuSel, runID)
								src := sources[i]
								oldErr := oldIntakeBindingValidate(oldIntakeSubjectBinding{
									ProjectID: projectID, WorkUnitID: workUnitID,
									ImplementationRunID:  runID,
									PolicyArtifactID:     policyArtifactID,
									PolicyArtifactDigest: paDigest,
									ResolvedPolicyDigest: rpDigest,
									Source:               src,
								})
								newErr := domain.IntakeSubjectBinding{
									ProjectID: projectID, WorkUnitID: workUnitID,
									SpecificationRunID:   runID,
									PolicyArtifactID:     policyArtifactID,
									PolicyArtifactDigest: paDigest,
									ResolvedPolicyDigest: rpDigest,
									Source:               src,
								}.Validate()
								if !sameBindingVerdict(oldErr, newErr) {
									t.Fatalf("rename changed the re-gate decision at corpus point %d: old=%v new=%v (project=%q run=%q wuSel=%d paID=%q paDig=%q rpDig=%q srcKind=%q)",
										corpus, oldErr, newErr, projectID, runID, wuSel, policyArtifactID, paDigest, rpDigest, src.Kind)
								}
								corpus++
							}
						}
					}
				}
			}
		}
	}
	if corpus == 0 {
		t.Fatal("empty corpus")
	}
}

func sameBindingVerdict(oldErr, newErr error) bool {
	if (oldErr == nil) != (newErr == nil) {
		return false
	}
	if oldErr == nil {
		return true
	}
	for _, sentinel := range []error{
		domain.ErrEmptyID,
		domain.ErrIntakeOccurrenceInconsistent,
		domain.ErrInvalidSpecificationSourceKind,
		domain.ErrSpecificationSourceInconsistent,
		domain.ErrEmptyField,
		domain.ErrNonPositive,
	} {
		if errors.Is(oldErr, sentinel) != errors.Is(newErr, sentinel) {
			return false
		}
	}
	return true
}

type oldIntakeSubjectBinding struct {
	ProjectID            domain.ProjectID
	WorkUnitID           domain.WorkUnitID
	ImplementationRunID  domain.RunID
	PolicyArtifactID     domain.ArtifactID
	PolicyArtifactDigest domain.Digest
	ResolvedPolicyDigest domain.Digest
	Source               domain.SpecificationSource
}

func oldIntakeBindingValidate(b oldIntakeSubjectBinding) error {
	if b.ProjectID == "" {
		return domain.ErrEmptyID
	}
	if b.WorkUnitID == "" {
		return domain.ErrEmptyID
	}
	if b.ImplementationRunID == "" {
		return domain.ErrEmptyID
	}
	if b.WorkUnitID != domain.WorkUnitIDForRun(b.ImplementationRunID) {
		return domain.ErrIntakeOccurrenceInconsistent
	}
	if b.PolicyArtifactID == "" {
		return domain.ErrEmptyID
	}
	if !contentaddr.Valid(string(b.PolicyArtifactDigest)) {
		return domain.ErrIntakeOccurrenceInconsistent
	}
	if !contentaddr.Valid(string(b.ResolvedPolicyDigest)) {
		return domain.ErrIntakeOccurrenceInconsistent
	}
	if b.PolicyArtifactDigest != b.ResolvedPolicyDigest {
		return domain.ErrIntakeOccurrenceInconsistent
	}
	return b.Source.Validate()
}
