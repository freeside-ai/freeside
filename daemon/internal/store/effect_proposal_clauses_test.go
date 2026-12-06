package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestIssueCommentNeedsTheDeferredDispositionItsSearchWasMadeFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-comment")
	search := duplicateRecord(t, fx, fx.findings[3].ID, domain.FollowUpSourceDeferredDisposition)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDuplicateSearch(ctx, search)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := allocateFiling(ctx, st, fx.commentProposal(t, search), "event-comment"); !errors.Is(err, domain.ErrFollowUpFilingSourceMismatch) {
		t.Fatalf("comment on a finding with no deferred disposition = %v, want ErrFollowUpFilingSourceMismatch", err)
	}
}

func TestFollowUpFilingDeferredSourceNeedsItsRowUnderTheNamedRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")
	conversation := adjudicationConversation(t, "conversation-deferred", []string{"reconsider"}, filingAt)
	invocation, feedback := adjudicationFeedback(t, conversation, "invocation-deferred-revision", 1)
	successor := successorAdjudication(
		t, fx.adjudication, feedback, "amended after discussion", filingAt.Add(2*time.Hour))
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putAdjudicationFeedbackAuthority(
			t, ctx, tx, fx.adjudication, conversation, invocation, "item-deferred-revision", 2,
		); err != nil {
			return err
		}
		return tx.PutFindingAdjudication(ctx, successor)
	}); err != nil {
		t.Fatalf("append the successor revision: %v", err)
	}
	source := fx.deferredSource()
	source.AdjudicationDigest = successor.Digest
	if _, err := allocateFiling(ctx, st, fx.proposal(t, fx.input(source)), "event-successor"); !errors.Is(err, domain.ErrFollowUpFilingSourceMismatch) {
		t.Fatalf("deferred source under a revision with no deferred row = %v, want ErrFollowUpFilingSourceMismatch", err)
	}
}
