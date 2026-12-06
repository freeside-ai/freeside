package signet

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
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

func TestNormalizeAttentionItemCarriesYieldHistoryWithoutMutation(t *testing.T) {
	t.Parallel()
	history := &domain.ReviewYieldHistory{
		Rounds:          []domain.ReviewYieldRound{{Round: 1, Outcome: domain.ReviewClean}},
		TerminalOutcome: domain.ReviewClean,
	}
	item := domain.AttentionItem{YieldHistory: history}

	normalized := normalizeAttentionItem(item)
	if normalized.YieldHistory == nil || len(normalized.YieldHistory.Rounds) != 1 {
		t.Fatalf("normalized yield history = %+v", normalized.YieldHistory)
	}
	normalized.YieldHistory.Rounds[0].Round = 2
	if item.YieldHistory.Rounds[0].Round != 1 {
		t.Fatalf("input yield history was mutated: %+v", item.YieldHistory)
	}
	legacy, err := json.Marshal(normalizeAttentionItem(domain.AttentionItem{}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(legacy), `"yield_history":null`) {
		t.Fatalf("legacy sync item = %s, want yield_history null", legacy)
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

func TestAuthoritativeStatusOverridesLaggingObservation(t *testing.T) {
	t.Parallel()
	invocation := domain.InvocationID("invocation-1")
	observedAt := time.Date(2026, 8, 15, 4, 0, 0, 0, time.UTC)
	observation := domain.RunObservation{
		RunID: "run-1",
		Milestones: []domain.RunMilestone{{
			RunID: "run-1", Kind: domain.MilestoneExecutionExportRecorded,
			InvocationID: &invocation, RecordedAt: observedAt.Add(-time.Minute),
		}},
		Invocations: []domain.InvocationObservation{{
			InvocationID: invocation, RunID: "run-1", Status: domain.ObservedStatusRunning,
			Live: true, ObservedAt: observedAt,
		}},
	}

	projected := withAuthoritativeInvocationStatuses(observation)
	if projected.Invocations[0].Status != domain.ObservedStatusCompleted || projected.Invocations[0].Live {
		t.Fatalf("projected invocation = %+v, want completed and not live", projected.Invocations[0])
	}
	if projected.Invocations[0].ObservedAt != observedAt {
		t.Fatalf("projected observed_at = %v, want %v", projected.Invocations[0].ObservedAt, observedAt)
	}
	if observation.Invocations[0].Status != domain.ObservedStatusRunning || !observation.Invocations[0].Live {
		t.Fatalf("input observation was mutated: %+v", observation.Invocations[0])
	}
}

func TestNormalizeAttentionItemNormalizesNestedAdjudicationArraysWithoutMutation(t *testing.T) {
	t.Parallel()
	item := domain.AttentionItem{
		FindingAdjudication: &domain.FindingAdjudicationBinding{
			Proposals: []domain.FindingAdjudicationProposal{{}},
		},
	}

	normalized := normalizeAttentionItem(item)
	proposal := normalized.FindingAdjudication.Proposals[0]
	if proposal.Evidence == nil || proposal.CitedRules == nil || proposal.Assumptions == nil ||
		proposal.OpenQuestions == nil || proposal.OfferedAlternatives == nil {
		t.Fatalf("normalized proposal retains nil arrays: %+v", proposal)
	}
	original := item.FindingAdjudication.Proposals[0]
	if original.Evidence != nil || original.CitedRules != nil || original.Assumptions != nil ||
		original.OpenQuestions != nil || original.OfferedAlternatives != nil {
		t.Fatalf("input proposal mutated: %+v", original)
	}
}

func TestNormalizeAttentionItemRendersEmptyReviewGuideListsWithoutMutation(t *testing.T) {
	t.Parallel()
	item := domain.AttentionItem{
		ReviewGuide: &domain.ReviewGuide{Stops: []domain.ReviewStop{{Title: "Start here"}}},
	}

	normalized := normalizeAttentionItem(item)
	body, err := json.Marshal(normalized.ReviewGuide)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"questions":[]`) || !strings.Contains(string(body), `"excerpts":[]`) {
		t.Fatalf("normalized review guide = %s, want empty questions and excerpts as []", body)
	}
	if item.ReviewGuide.Questions != nil || item.ReviewGuide.Stops[0].Excerpts != nil {
		t.Fatalf("input review guide mutated: %+v", item.ReviewGuide)
	}
}

func TestSnapshotAheadOfTheServerRevisionIsInvalid(t *testing.T) {
	t.Parallel()
	state := store.ServerState{SyncEpoch: "epoch-1", Revision: 4}
	if err := validateSnapshot(state, store.Snapshot{EntityVersion: 1, AsOfRevision: 4}); err != nil {
		t.Fatalf("snapshot at the server revision = %v, want valid", err)
	}
	if err := validateSnapshot(state, store.Snapshot{EntityVersion: 1, AsOfRevision: 5}); !errors.Is(err, ErrInvalidSyncSnapshot) {
		t.Fatalf("snapshot past the server revision = %v, want ErrInvalidSyncSnapshot", err)
	}
}

func TestInfrastructureErrorIsNotAnIntegrityContradiction(t *testing.T) {
	t.Parallel()
	infrastructure := errors.New("database is locked")
	if err := asRunObservationIntegrityError(infrastructure); errors.Is(err, ErrRunObservationIntegrity) {
		t.Fatalf("infrastructure error tagged %v, want it returned untagged", err)
	}
	contradiction := fmt.Errorf("milestone: %w", domain.ErrParentKeyMismatch)
	if err := asRunObservationIntegrityError(contradiction); !errors.Is(err, ErrRunObservationIntegrity) {
		t.Fatalf("parent-key mismatch = %v, want ErrRunObservationIntegrity", err)
	}
}

func TestNilBlobStoreServesReferencesAbsentAndInlineTextAvailable(t *testing.T) {
	t.Parallel()
	digest := domain.Digest("sha256:" + strings.Repeat("b", 64))
	item := domain.AttentionItem{
		EvidenceSnapshot: []domain.Artifact{{Digest: digest, Metadata: domain.EvidenceMetadata{Availability: domain.EvidenceAvailable}}},
		AgentClaims: []domain.AgentClaim{
			{Label: "referenced", Digest: digest, Metadata: domain.EvidenceMetadata{Availability: domain.EvidenceAvailable}},
			{Label: "inline", Digest: digest, Text: &domain.ClaimText{}},
		},
	}
	projected := projectEvidenceAvailability(item, nil)
	if got := projected.EvidenceSnapshot[0].Metadata.Availability; got != domain.EvidenceBytesAbsent {
		t.Fatalf("evidence without a blob store = %q, want bytes_absent", got)
	}
	if got := projected.AgentClaims[0].Metadata.Availability; got != domain.EvidenceBytesAbsent {
		t.Fatalf("referenced claim without a blob store = %q, want bytes_absent", got)
	}
	if got := projected.AgentClaims[1].Metadata.Availability; got != domain.EvidenceAvailable {
		t.Fatalf("inline text claim without a blob store = %q, want available", got)
	}
	if item.EvidenceSnapshot[0].Metadata.Availability != domain.EvidenceAvailable ||
		item.AgentClaims[0].Metadata.Availability != domain.EvidenceAvailable {
		t.Fatalf("input item was mutated: %+v", item)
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
