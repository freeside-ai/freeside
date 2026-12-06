package domain

import (
	"errors"
	"testing"
	"time"
)

func TestIssueCommentResponseNamesACommentOnlyOnSuccess(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	comment := int64(40)
	cases := []struct {
		name      string
		class     FollowUpFilingResponseClass
		commentID *int64
		want      error
	}{
		{"success naming its comment", FollowUpFilingResponseSuccess, &comment, nil},
		{"success naming no comment", FollowUpFilingResponseSuccess, nil, ErrIssueCommentLedgerInconsistent},
		{"transient rejection naming a comment", FollowUpFilingResponseTransientRejection, &comment, ErrIssueCommentLedgerInconsistent},
		{"definite rejection naming a comment", FollowUpFilingResponseDefiniteRejection, &comment, ErrIssueCommentLedgerInconsistent},
		{"unproven naming a comment", FollowUpFilingResponseUnproven, &comment, ErrIssueCommentLedgerInconsistent},
		{"unproven naming no comment", FollowUpFilingResponseUnproven, nil, nil},
	}
	for _, tc := range cases {
		err := IssueCommentAttemptResponse{Class: tc.class, CommentID: tc.commentID, RecordedAt: at}.validate()
		if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("%s: validate = %v, want %v", tc.name, err, tc.want)
		}
	}
}
