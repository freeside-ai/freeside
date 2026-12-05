package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRemediationInstructionsKeepTheirBytes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		instruction string
		sha256      string
	}{
		"remediation":      {remediationInstruction, "ce209fa2f0d7ded22418220914aa1e2814b1c3a349f8b7e4ffb1e4ec39eaee52"},
		"simplification":   {simplificationInstruction, "fb6337fa65921dcef8c2826391de9d1112112aadbd0f9683f91e5f33965dac87"},
		"handoff conflict": {handoffConflictInstruction, "a157e19dee245c8b6654a762483ccbe45533666eaffb90b572b577685bcc689d"},
		"check failure":    {checkFailureInstruction, "0a67cbfc42df7afb99dd3340230cb3430f52027418f19f9d3377eef65c9c3f80"},
	} {
		sum := sha256.Sum256([]byte(tc.instruction))
		if got := hex.EncodeToString(sum[:]); got != tc.sha256 {
			t.Errorf("%s instruction digest = %s, want %s: an edit changes every stored input's digest", name, got, tc.sha256)
		}
	}
}

func TestRemediationRequestAnswersFindingsOrAConflictOnly(t *testing.T) {
	t.Parallel()
	adjudication := domain.Digest(contentaddr.Sum([]byte("adjudication")))
	findings := []domain.FindingID{"finding-1"}
	for _, tc := range []struct {
		name    string
		request remediationInvocationRequest
		want    bool
	}{
		{"adjudicated findings", remediationInvocationRequest{AdjudicationDigest: adjudication, FindingIDs: findings}, true},
		{"nothing under a successor authority", remediationInvocationRequest{SuccessorPublicationID: "publication-2"}, true},
		{"nothing outside a successor authority", remediationInvocationRequest{}, false},
		{"an adjudication without findings", remediationInvocationRequest{AdjudicationDigest: adjudication}, false},
		{"findings without an adjudication", remediationInvocationRequest{FindingIDs: findings, SuccessorPublicationID: "publication-2"}, false},
		{"an invalid adjudication digest", remediationInvocationRequest{AdjudicationDigest: "adjudication", FindingIDs: findings}, false},
	} {
		if got := tc.request.answersFindingsOrConflict(); got != tc.want {
			t.Errorf("%s: answersFindingsOrConflict = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestRemediationTransitionHoldsACheckFailureToACleanReview(t *testing.T) {
	t.Parallel()
	successor := &domain.PublicationSuccessor{}
	checkFailure := authenticatedRemediationTransition{checkFailure: successor}
	if !checkFailure.admitsReviewOutcome(domain.ReviewClean) {
		t.Error("a check_failure remediation refused the clean review it answers")
	}
	if checkFailure.admitsReviewOutcome(domain.ReviewFindings) {
		t.Error("a check_failure remediation answered a review with findings, which go to a person first")
	}
	handoff := authenticatedRemediationTransition{handoffConflict: successor}
	for _, outcome := range []domain.ReviewOutcome{domain.ReviewClean, domain.ReviewFindings} {
		if !handoff.admitsReviewOutcome(outcome) {
			t.Errorf("a handoff conflict's remediation refused the converged %s review its head passed", outcome)
		}
	}
}

func TestCheckFailureAccountRevalidatesEachStoredExcerpt(t *testing.T) {
	t.Parallel()
	valid := []byte("--- FAIL: TestThing\n")
	unscreened := []byte("ok\xff\xfe")
	validDigest := domain.Digest(contentaddr.Sum(valid))
	unscreenedDigest := domain.Digest(contentaddr.Sum(unscreened))
	artifacts := &findingAdjudicationArtifactStore{bodies: map[domain.Digest][]byte{
		validDigest: valid, unscreenedDigest: unscreened,
	}}
	record := func(digest domain.Digest) domain.RequiredCheckFailure {
		return domain.RequiredCheckFailure{Jobs: []domain.CheckFailureJob{{Name: "test", ExcerptDigest: digest}}}
	}
	recordDigest := domain.Digest(contentaddr.Sum([]byte("record")))
	account, err := checkFailureAccount(artifacts, recordDigest, record(validDigest))
	if err != nil || len(account.Jobs) != 1 || account.Jobs[0].Excerpt != string(valid) || account.RecordDigest != recordDigest {
		t.Fatalf("account of a screened excerpt = %+v, %v", account, err)
	}
	if _, err := checkFailureAccount(artifacts, recordDigest, record(unscreenedDigest)); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("account of a stored excerpt that fails screening = %v, want ErrParentKeyMismatch", err)
	}
}

func TestAuthenticateRemediationInputWithNoArtifactStoreStaysLoud(t *testing.T) {
	t.Parallel()
	err := authenticateRemediationInput(nil, authenticatedRemediationTransition{})
	if err == nil || errors.Is(err, errRemediationMarkerUnreadable) || errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("authenticate with no artifact store = %v, want a loud error that quarantines nothing", err)
	}
	if !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("authenticate with no artifact store = %v, want it named as unavailable", err)
	}
}
