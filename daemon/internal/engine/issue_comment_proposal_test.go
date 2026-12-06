package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func seedIssueCommentTrust(t *testing.T, f *findingAdjudicationFixture, allow bool) {
	t.Helper()
	input := domain.AutomationTrustProfileInput{
		Repo: "owner/repo", RepositoryID: 123,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanPlanPreferred,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: f.record.ConfigurationDigest,
		},
	}
	if allow {
		input.AllowIssueCommentWorkflows = true
		input.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
			{Path: ".github/workflows/triage.yml", Digest: adjudicationDigest("9")},
		}
	}
	profile, err := domain.NewAutomationTrustProfile(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(f.ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(f.ctx, profile, time.Date(2026, 8, 24, 4, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatal(err)
	}
}

func assertIssueCommentRefusedNotice(t *testing.T, f *findingAdjudicationFixture, state followUpFilingState) {
	t.Helper()
	if len(state.notices) != 1 {
		t.Fatalf("notices = %d, want 1", len(state.notices))
	}
	notice := state.notices[0]
	if notice.ID != issueCommentRefusedItemID(f.task.RunID) || notice.HealthDiagnostic == nil ||
		notice.HealthDiagnostic.Code != "issue_comment_refused" ||
		notice.Posture == nil || *notice.Posture != domain.HealthPostureAdvisory ||
		!strings.Contains(notice.Reason, "owner/repo") {
		t.Fatalf("notice = %#v, want the run's issue_comment_refused advisory", notice)
	}
}

func assertOneCommentCard(t *testing.T, f *findingAdjudicationFixture, state followUpFilingState) {
	t.Helper()
	if len(state.instances) != 1 || len(state.cards) != 1 || len(state.notices) != 0 {
		t.Fatalf("instances, cards, notices = %d, %d, %d, want 1, 1, 0",
			len(state.instances), len(state.cards), len(state.notices))
	}
	instance, card := state.instances[0], state.cards[0]
	search, err := readDuplicateSearch(t, f, state.artifact)
	if err != nil {
		t.Fatal(err)
	}
	comment := instance.Proposal.CommentProposal
	if instance.Proposal.Kind != domain.EffectIssueComment || comment == nil ||
		comment.IssueNumber != 41 || comment.Repository.RepositoryID != 123 ||
		comment.Source.SearchDigest != search.Digest || comment.Source.FindingID != f.finding.ID ||
		instance.Admission.ExportIdentity != state.artifact.Digest || instance.Admission.EmissionOrdinal != 1 {
		t.Fatalf("instance = %#v, want one comment on issue 41", instance)
	}
	if card.Reason != "Decide whether to comment on the matching issue" ||
		len(card.ArtifactDigests) != 1 || card.ArtifactDigests[0] != instance.Proposal.Digest {
		t.Fatalf("card = %#v", card)
	}
	if err := publicationtext.ScreenIssueBody(
		comment.Body.Ruleset, comment.Body.Text, domain.MaxFollowUpFilingBodyBytes); err != nil ||
		!strings.HasPrefix(comment.Body.Text, issueCommentLead) ||
		!strings.Contains(comment.Body.Text, "Why it matches: candidate-1 already tracks this work.") {
		t.Fatalf("body = %q (screen %v)", comment.Body.Text, err)
	}
}

func TestDuplicateSearchMatchProposesAComment(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, nil)
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, true)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchMatch)
	reconcileFollowUpFiling(t, f, productionReviewPassed)
	state := readFollowUpFilingState(t, f, 1)
	assertOneCommentCard(t, f, state)

	replayFollowUpFiling(t, f, state.artifact)
	if again := readFollowUpFilingState(t, f, 1); len(again.instances) != 1 || len(again.cards) != 1 {
		t.Fatalf("after replay: instances, cards = %d, %d, want 1, 1", len(again.instances), len(again.cards))
	}
}

func TestDuplicateSearchMatchUnderAnUnacceptedProfileRaisesTheNotice(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, nil)
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, false)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchMatch)
	reconcileFollowUpFiling(t, f, productionReviewPassed)
	state := readFollowUpFilingState(t, f, 1)
	if len(state.instances) != 0 || len(state.cards) != 0 {
		t.Fatalf("instances, cards = %d, %d, want 0, 0", len(state.instances), len(state.cards))
	}
	assertIssueCommentRefusedNotice(t, f, state)
}

func TestDuplicateSearchNewProposesNoComment(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, nil)
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, true)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchNew)
	reconcileFollowUpFiling(t, f, productionReviewPassed)
	assertOneFilingCard(t, f, readFollowUpFilingState(t, f, 1), domain.FollowUpSourceDeferredDisposition)
}

func TestSeparateWorkDuplicateProposesTheComment(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteParkSeparateWork, nil)
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, true)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchMatch)
	reconcileFollowUpFiling(t, f, productionReviewPending)
	acceptFindingAdjudicationItem(t, f, productionReviewItemID(f.task.RunID, 1))
	artifact := readFollowUpFilingState(t, f, 1).artifact
	routes := map[domain.FindingID]domain.AdjudicationRoute{f.finding.ID: domain.RouteParkSeparateWork}
	var revisions [3]int64
	for pass := range revisions {
		if err := f.workflow.proposeSeparateWorkFilings(f.ctx, f.task, artifact, routes); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		server, err := f.store.ServerState(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		revisions[pass] = server.Revision
	}
	state := readFollowUpFilingState(t, f, 1)
	if revisions[1] != revisions[2] {
		t.Fatalf("revisions = %v, want no write after the comment", revisions)
	}
	if len(state.instances) != 1 || state.instances[0].Proposal.Kind != domain.EffectIssueComment {
		t.Fatalf("instances = %#v, want one comment", state.instances)
	}
}

func TestIssueCommentTextFallsBackOnAScreenRefusal(t *testing.T) {
	t.Parallel()
	search := domain.DuplicateSearch{Reason: "candidate-1 tracks it."}
	entry := domain.FindingAdjudicationEntry{Rationale: "adjacent"}
	cases := []struct {
		name     string
		finding  domain.Finding
		fallback string
		suffix   string
	}{
		{
			name:     "own finding",
			finding:  domain.Finding{ID: "review-0a1b", Message: "ping @someone about this"},
			fallback: issueCommentFallbackBody, suffix: " (review-0a1b)",
		},
		{
			name: "external finding",
			finding: domain.Finding{
				ID: "external-0a1b", Message: "ping @someone about this",
				External: &domain.ExternalFindingProvenance{ReviewerLogin: "reviewer"},
			},
			fallback: externalIssueCommentFallbackBody, suffix: " (external-0a1b)",
		},
		{
			name:     "an ID the screen refuses",
			finding:  domain.Finding{ID: "@someone", Message: "ping @someone about this"},
			fallback: issueCommentFallbackBody, suffix: "",
		},
	}
	for _, tc := range cases {
		got := issueCommentText(tc.finding, entry, search)
		if want := fmt.Sprintf(tc.fallback, tc.suffix); got.Text != want {
			t.Errorf("%s: body = %q, want %q", tc.name, got.Text, want)
		}
		if err := publicationtext.ScreenIssueBody(
			got.Ruleset, got.Text, domain.MaxFollowUpFilingBodyBytes); err != nil {
			t.Errorf("%s: fallback fails the screen: %v", tc.name, err)
		}
	}
}

var commentGateOff = map[string]string{string(domain.WorkflowGateIssueComment): "false"}

func TestDuplicateSearchMatchWithTheGateOffApprovesByPolicy(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteParkSeparateWork, commentGateOff)
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, true)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchMatch)
	reconcileFollowUpFiling(t, f, productionReviewPending)
	acceptFindingAdjudicationItem(t, f, productionReviewItemID(f.task.RunID, 1))
	artifact := readFollowUpFilingState(t, f, 1).artifact
	routes := map[domain.FindingID]domain.AdjudicationRoute{f.finding.ID: domain.RouteParkSeparateWork}
	var revisions [2]int64
	for pass := range revisions {
		if err := f.workflow.proposeSeparateWorkFilings(f.ctx, f.task, artifact, routes); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		server, err := f.store.ServerState(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		revisions[pass] = server.Revision
	}
	state := readFollowUpFilingState(t, f, 1)
	if revisions[0] != revisions[1] {
		t.Fatalf("revisions = %v, want no write after the policy approval", revisions)
	}
	if len(state.instances) != 1 || len(state.cards) != 0 || len(state.notices) != 0 {
		t.Fatalf("instances, cards, notices = %d, %d, %d, want 1, 0, 0",
			len(state.instances), len(state.cards), len(state.notices))
	}
	var approved store.ApprovedIssueComment
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		var err error
		approved, err = tx.ApprovedIssueComment(f.ctx, state.instances[0].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !approved.ByPolicy || approved.IssueNumber != 41 || approved.RepositoryID != 123 {
		t.Fatalf("approved = %+v, want a policy approval on issue 41", approved)
	}
}

func TestDuplicateSearchMatchUnderAMalformedGateTakesTheCard(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer,
		map[string]string{string(domain.WorkflowGateIssueComment): "sometimes"})
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, true)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchMatch)
	reconcileFollowUpFiling(t, f, productionReviewPassed)
	assertOneCommentCard(t, f, readFollowUpFilingState(t, f, 1))
}

func TestDuplicateSearchMatchWithTheGateOffUnderAnUnacceptedProfileRaisesTheNotice(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, commentGateOff)
	seedFollowUpFilingSubject(t, f, true)
	seedIssueCommentTrust(t, f, false)
	stubOpenIssues(t, f, http.StatusOK, twoOpenIssues...)
	scriptDuplicateSearch(f, fake.DuplicateSearchMatch)
	reconcileFollowUpFiling(t, f, productionReviewPassed)
	state := readFollowUpFilingState(t, f, 1)
	if len(state.instances) != 0 || len(state.cards) != 0 {
		t.Fatalf("instances, cards = %d, %d, want 0, 0", len(state.instances), len(state.cards))
	}
	assertIssueCommentRefusedNotice(t, f, state)
}

func TestExternalIssueCommentOverTheLimitTakesTheFallbackUncut(t *testing.T) {
	t.Parallel()
	finding := domain.Finding{
		ID: "review-0a1b", Message: "Retry budget is unbounded",
		External: &domain.ExternalFindingProvenance{ReviewerLogin: "maintainer"},
	}
	entry := domain.FindingAdjudicationEntry{Rationale: strings.Repeat("Adjacent to the goal. ", 1000)}
	body := issueCommentText(finding, entry, domain.DuplicateSearch{})
	if want := fmt.Sprintf(externalIssueCommentFallbackBody, " (review-0a1b)"); body.Text != want {
		t.Fatalf("body = %.200q, want the external fallback", body.Text)
	}
}

func TestIssueCommentsAcceptedErrsOnlyOnACancelledContext(t *testing.T) {
	t.Parallel()
	f := newFollowUpFilingFixture(t, domain.FindingSeverityP2, domain.RouteDefer, nil)
	target := domain.FollowUpFilingTarget{Repo: "owner/unprofiled", RepositoryID: 9}
	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		accepted, err := issueCommentsAccepted(f.ctx, tx, target)
		if accepted || err != nil {
			t.Fatalf("no profile: accepted, err = %v, %v, want false, nil", accepted, err)
		}
		if _, err := issueCommentsAccepted(cancelled, tx, target); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context: err = %v, want context.Canceled", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
