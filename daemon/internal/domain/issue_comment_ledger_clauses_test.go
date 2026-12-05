package domain_test

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestIssueCommentLedgerSuccessAnswersTheDispatchedAttemptAndLedgers(t *testing.T) {
	t.Parallel()
	intent := commentIntentAfter(t, commentPreDispatch(7), commentAttempt, commentLedgerSuccess(900))
	if len(intent.Attempts) != 1 {
		t.Fatalf("attempts = %d, want 1", len(intent.Attempts))
	}
	response := intent.Attempts[0].Response
	if response == nil || response.Class != domain.FollowUpFilingResponseSuccess ||
		response.CommentID == nil || *response.CommentID != 900 {
		t.Fatalf("last attempt response = %+v, want success naming comment 900", response)
	}
	if intent.Terminal == nil || intent.Terminal.Outcome != domain.FollowUpFilingLedgered {
		t.Fatalf("terminal = %+v, want ledgered", intent.Terminal)
	}
}

func TestIssueCommentIntentValidateRefusesAnAttemptAfterANonTransientAttempt(t *testing.T) {
	t.Parallel()
	transient := commentResponse(domain.FollowUpFilingResponseTransientRejection)
	base := commentIntentAfter(t, commentPreDispatch(7), commentAttempt, transient, commentAttempt)
	for _, class := range []domain.FollowUpFilingResponseClass{
		domain.FollowUpFilingResponseDefiniteRejection,
		domain.FollowUpFilingResponseUnproven,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			intent := base
			intent.Attempts = append([]domain.IssueCommentAttempt{}, base.Attempts...)
			first := *intent.Attempts[0].Response
			first.Class = class
			intent.Attempts[0].Response = &first
			if err := intent.Validate(); !errors.Is(err, domain.ErrIssueCommentLedgerInconsistent) {
				t.Fatalf("Validate = %v, want ErrIssueCommentLedgerInconsistent", err)
			}
		})
	}
}
