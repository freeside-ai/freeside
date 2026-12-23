package daemoncompose

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestPrerequisiteWatchRecordsOnlyVerifiedIssueStates(t *testing.T) {
	t.Parallel()
	errIssue := errors.New("issue read failed")
	errIdentity := errors.New("repository read failed")
	for name, tc := range map[string]struct {
		issueErr     error
		issueNumber  int
		repositoryID int64
		identityErr  error
		wantFact     bool
		wantFailure  error
	}{
		"verified":                 {issueNumber: 12, repositoryID: tipWatchRepositoryID, wantFact: true},
		"failed issue read":        {issueErr: errIssue, repositoryID: tipWatchRepositoryID, wantFailure: errIssue},
		"another issue answers":    {issueNumber: 13, repositoryID: tipWatchRepositoryID, wantFailure: domain.ErrParentKeyMismatch},
		"replaced repository":      {issueNumber: 12, repositoryID: tipWatchRepositoryID + 1, wantFailure: domain.ErrRepositoryIdentityMismatch},
		"unreadable repository id": {issueNumber: 12, identityErr: errIdentity, wantFailure: errIdentity},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := schedTestStore(t)
			submitted := activeResourceTestTime.Add(-time.Minute)
			if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				_, err := tx.AppendIssueStateFact(t.Context(), domain.IssueStateFact{
					Repo: "owner/repo", RepositoryID: tipWatchRepositoryID, IssueNumber: 12,
					State: domain.IssueClosed, ClosedByCommitSHA: "deadbeef",
					ObservedAt: submitted.Add(-time.Hour),
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			r := (&tipWatchHarness{tip: tipA, now: activeResourceTestTime}).reconciler(st)
			r.prerequisiteWatches = func(context.Context) ([]engine.PrerequisiteWatch, error) {
				return []engine.PrerequisiteWatch{
					{Repo: "owner/repo", RepositoryID: tipWatchRepositoryID, IssueNumber: 12, ObservedSince: submitted},
				}, nil
			}
			r.issue = func(context.Context, string, int) (publish.IssueObservation, error) {
				return publish.IssueObservation{
					Number: tc.issueNumber, State: "closed", ClosedByCommitSHA: "deadbeef",
				}, tc.issueErr
			}
			r.observeRepositoryID = func(context.Context, string) (int64, error) {
				return tc.repositoryID, tc.identityErr
			}

			failures := reconcileTipWatch(t, r)
			if tc.wantFailure == nil && len(failures) != 0 {
				t.Fatalf("failures = %v, want none", failures)
			}
			if tc.wantFailure != nil && (len(failures) != 1 || !errors.Is(failures[0], tc.wantFailure)) {
				t.Fatalf("failures = %v, want %v", failures, tc.wantFailure)
			}
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				unmerged, err := tx.UnmergedPrerequisites(t.Context(), tipWatchRepositoryID, []int{12}, submitted)
				if err == nil && (len(unmerged) == 0) != tc.wantFact {
					t.Fatalf("unmerged = %+v, want cleared %t", unmerged, tc.wantFact)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
