package signet

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAuthenticateSpecificationDiscussionArtifact(t *testing.T) {
	t.Parallel()
	id := domain.ArtifactID("spec-discussion-command-1")
	digest := domain.Digest("sha256:" + strings.Repeat("a", 64))
	producer := domain.InvocationID("inv-specify-run-1")
	valid := domain.Artifact{
		ID: id, Type: domain.ArtifactKindResearch, Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: producer,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1,
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Source:    domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}
	if !authenticatesSpecificationDiscussionArtifact(valid, id, digest, producer) {
		t.Fatal("valid discussion artifact was rejected")
	}
	for name, mutate := range map[string]func(*domain.Artifact){
		"retargeted id": func(artifact *domain.Artifact) { artifact.ID = "spec-discussion-other" },
		"wrong digest":  func(artifact *domain.Artifact) { artifact.Digest = "sha256:" + domain.Digest(strings.Repeat("b", 64)) },
		"wrong kind":    func(artifact *domain.Artifact) { artifact.Type = domain.ArtifactKindSpecification },
		"wrong producer": func(artifact *domain.Artifact) {
			artifact.Provenance.ProducerInvocationID = "inv-specify-other"
		},
		"agent producer": func(artifact *domain.Artifact) {
			artifact.Provenance.ProducerClass = domain.ProducerAgent
		},
		"head bound": func(artifact *domain.Artifact) {
			artifact.Provenance.HeadBinding = domain.HeadBound
			artifact.Provenance.SourceHeadSHA = "cafebabe"
		},
		"sensitive": func(artifact *domain.Artifact) {
			artifact.Provenance.SensitivityClass = domain.SensitivitySensitive
		},
	} {
		t.Run(name, func(t *testing.T) {
			artifact := valid
			mutate(&artifact)
			if authenticatesSpecificationDiscussionArtifact(artifact, id, digest, producer) {
				t.Fatalf("corrupt discussion artifact authenticated: %+v", artifact)
			}
		})
	}
}

func TestPublicationAuthorityExclusivityRejectsReadyAndBlocked(t *testing.T) {
	t.Parallel()
	err := validatePublicationAuthorityExclusivity("run-1", true, true, false, true)
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("validatePublicationAuthorityExclusivity() = %v, want ErrParentKeyMismatch", err)
	}
	if err := validatePublicationAuthorityExclusivity("run-1", true, true, true, true); err != nil {
		t.Fatalf("resolved rerun authority = %v, want nil", err)
	}
	if err := validatePublicationAuthorityExclusivity("run-1", true, true, true, false); err == nil {
		t.Fatal("ready before the last publication block passed authentication")
	}
}

func TestEffectProposalArmsWithAMergeOrRevisionFailClosed(t *testing.T) {
	t.Parallel()
	repository := domain.FollowUpFilingRepository{Repo: "owner/repo", RepositoryID: 42}
	project := domain.Project{ID: "proj-1", Repo: repository.Repo, RepositoryID: repository.RepositoryID}
	merge := &domain.ProspectiveMerge{CandidateHeadSHA: "cafebabe", BaseRef: "main", BaseSHA: "deadbeef"}
	adoption := domain.EffectProposal{Kind: domain.EffectImagePolicyAdoption, AdoptionProposal: &domain.ImagePolicyAdoptionParameters{RegistryAuthorities: []string{}}}
	filing := domain.EffectProposal{Kind: domain.EffectFollowUpFiling, FilingProposal: &domain.FollowUpFilingParameters{Repository: repository}}
	comment := domain.EffectProposal{Kind: domain.EffectIssueComment, CommentProposal: &domain.IssueCommentParameters{Repository: repository}}
	arms := map[string]func(superseded *domain.EffectProposal, merge *domain.ProspectiveMerge) error{
		"image_policy_adoption": func(s *domain.EffectProposal, m *domain.ProspectiveMerge) error {
			_, err := imagePolicyAdoptionFacts(project, adoption, s, m)
			return err
		},
		"follow_up_filing": func(s *domain.EffectProposal, m *domain.ProspectiveMerge) error {
			_, err := followUpFilingFacts(project, filing, s, m)
			return err
		},
		"issue_comment": func(s *domain.EffectProposal, m *domain.ProspectiveMerge) error {
			_, err := issueCommentFacts(project, comment, s, m)
			return err
		},
	}
	for name, facts := range arms {
		if err := facts(nil, nil); err != nil {
			t.Fatalf("%s without a merge or revision = %v, want facts", name, err)
		}
		if err := facts(nil, merge); !errors.Is(err, ErrInvalidSyncSnapshot) {
			t.Fatalf("%s with a merge = %v, want ErrInvalidSyncSnapshot", name, err)
		}
		if err := facts(&domain.EffectProposal{}, nil); !errors.Is(err, ErrInvalidSyncSnapshot) {
			t.Fatalf("%s with a revision = %v, want ErrInvalidSyncSnapshot", name, err)
		}
	}
	closure := domain.EffectProposal{Kind: domain.EffectSourceIssueClosure, ClosureProposal: &domain.SourceIssueClosureParameters{}}
	if _, _, err := sourceIssueClosureFacts(domain.AttentionItem{PRHeadSHA: merge.CandidateHeadSHA}, closure, nil, merge); err != nil {
		t.Fatalf("closure at the item head = %v, want facts", err)
	}
	if _, _, err := sourceIssueClosureFacts(domain.AttentionItem{PRHeadSHA: "0badc0de"}, closure, nil, merge); !errors.Is(err, ErrInvalidSyncSnapshot) {
		t.Fatalf("closure whose merge names another head = %v, want ErrInvalidSyncSnapshot", err)
	}
}
