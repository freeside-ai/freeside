package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestIssueCommentReasonIsCutSoTheFindingStillFits(t *testing.T) {
	t.Parallel()
	finding := domain.Finding{ID: "review-0a1b", Message: "The sync client retries without a budget."}
	search := domain.DuplicateSearch{Reason: strings.Repeat("Matches the retry bug. ", 2000)}
	body := issueCommentText(finding, domain.FindingAdjudicationEntry{Rationale: "adjacent"}, search)
	if !strings.Contains(body.Text, finding.Message) {
		t.Fatalf("a long search reason pushed the finding out of the comment (%d bytes)", len(body.Text))
	}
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
