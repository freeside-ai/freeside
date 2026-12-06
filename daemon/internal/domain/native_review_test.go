package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func nativeReviewObservations() (findings, clean domain.NativeReviewObservation) {
	at := time.Date(2026, 10, 2, 13, 0, 0, 0, time.UTC)
	findings = domain.NativeReviewObservation{
		Repo: "owner/repo", RepositoryID: 84958515, PRNumber: 450,
		Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewFindings,
		NativeID: 900100, AuthorLogin: "chatgpt-codex-connector",
		ReviewCommitSHA: "cafebabe", ReviewState: "COMMENTED", BindingHeadSHA: "cafebabe",
		SubmittedAt: at, ObservedAt: at,
		Findings: []domain.Finding{{
			ID: "native-comment-800200", RunID: "run-1", Source: "codex_github",
			Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 42, EndLine: 42},
			Message:  "unchecked error", RawText: "P2: the error return is dropped", CreatedAt: at,
		}},
	}
	clean = domain.NativeReviewObservation{
		Repo: "owner/repo", RepositoryID: 84958515, PRNumber: 450,
		Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewCleanPass,
		NativeID: 700300, AuthorLogin: "chatgpt-codex-connector", BindingHeadSHA: "cafebabe",
		SubmittedAt: at, ObservedAt: at,
	}
	return findings, clean
}

func TestNativeReviewObservationHoldsKindShapeAndThirdPartyText(t *testing.T) {
	t.Parallel()
	findings, clean := nativeReviewObservations()
	for name, observation := range map[string]domain.NativeReviewObservation{"findings": findings, "clean": clean} {
		if err := observation.Validate(); err != nil {
			t.Fatalf("valid %s observation: %v", name, err)
		}
	}
	tooLarge := strings.Repeat("x", domain.MaxNativeReviewTextBytes+1)
	cases := []struct {
		name   string
		base   domain.NativeReviewObservation
		mutate func(*domain.NativeReviewObservation)
		want   error
	}{
		{
			"findings review without its commit", findings,
			func(o *domain.NativeReviewObservation) { o.ReviewCommitSHA = "" }, domain.ErrEmptyField,
		},
		{
			"findings review without its state", findings,
			func(o *domain.NativeReviewObservation) { o.ReviewState = "" }, domain.ErrEmptyField,
		},
		{
			"clean pass carrying a commit", clean,
			func(o *domain.NativeReviewObservation) { o.ReviewCommitSHA = "cafebabe" }, domain.ErrNativeReviewInconsistent,
		},
		{
			"clean pass carrying a state", clean,
			func(o *domain.NativeReviewObservation) { o.ReviewState = "COMMENTED" }, domain.ErrNativeReviewInconsistent,
		},
		{
			"clean pass carrying findings", clean,
			func(o *domain.NativeReviewObservation) { o.Findings = findings.Findings }, domain.ErrNativeReviewInconsistent,
		},
		{
			"author login not UTF-8", findings,
			func(o *domain.NativeReviewObservation) { o.AuthorLogin = "bad\xff" }, domain.ErrNativeReviewTextNotUTF8,
		},
		{
			"review commit too large", findings,
			func(o *domain.NativeReviewObservation) { o.ReviewCommitSHA = tooLarge }, domain.ErrNativeReviewTextTooLarge,
		},
		{
			"review state not UTF-8", findings,
			func(o *domain.NativeReviewObservation) { o.ReviewState = "bad\xff" }, domain.ErrNativeReviewTextNotUTF8,
		},
		{
			"finding message too large", findings,
			func(o *domain.NativeReviewObservation) { o.Findings[0].Message = tooLarge }, domain.ErrNativeReviewTextTooLarge,
		},
		{
			"finding raw text not UTF-8", findings,
			func(o *domain.NativeReviewObservation) { o.Findings[0].RawText = "bad\xff" }, domain.ErrNativeReviewTextNotUTF8,
		},
		{
			"finding location path too large", findings,
			func(o *domain.NativeReviewObservation) { o.Findings[0].Location.Path = tooLarge }, domain.ErrNativeReviewTextTooLarge,
		},
		{
			"finding source other than the provider", findings,
			func(o *domain.NativeReviewObservation) { o.Findings[0].Source = "codex_cli" }, domain.ErrNativeReviewInconsistent,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			observation := tc.base
			if len(observation.Findings) > 0 {
				finding := observation.Findings[0]
				location := *finding.Location
				finding.Location = &location
				observation.Findings = []domain.Finding{finding}
			}
			tc.mutate(&observation)
			if err := observation.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}
