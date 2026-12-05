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

func TestSeparateWorkCommentIsRefusedOnceItsAdjudicationIsRevised(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")

	revise := func(prior domain.FindingAdjudication, name string, at time.Time) domain.FindingAdjudication {
		t.Helper()
		conversation := adjudicationConversation(t, domain.ConversationID("conversation-"+name), []string{"reconsider"}, at)
		invocation, feedback := adjudicationFeedback(t, conversation, domain.InvocationID("invocation-"+name), 1)
		successor := successorAdjudication(t, prior, feedback, "amended in "+name, at.Add(time.Minute))
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			if err := putAdjudicationFeedbackAuthority(
				t, ctx, tx, prior, conversation, invocation, domain.ItemID("item-"+name), 2,
			); err != nil {
				return err
			}
			return tx.PutFindingAdjudication(ctx, successor)
		}); err != nil {
			t.Fatalf("append %s: %v", name, err)
		}
		return successor
	}

	searched := fx
	searched.adjudication = revise(fx.adjudication, "first-revision", filingAt.Add(2*time.Hour))
	search := duplicateRecord(t, searched, fx.findings[1].ID, domain.FollowUpSourceSeparateWorkVerdict)
	if err := putDuplicateSearch(ctx, st, search); err != nil {
		t.Fatalf("search the separate-work finding: %v", err)
	}
	proposal := fx.commentProposal(t, search)
	approve, approveCommand := openFilingCard(t, ctx, st, fx, proposal, "event-approve", domain.ActionApprove)
	decline, declineCommand := openFilingCard(t, ctx, st, fx, proposal, "event-decline", domain.ActionDecline)

	revise(searched.adjudication, "second-revision", filingAt.Add(4*time.Hour))

	if _, err := getFiling(ctx, st, approve.ID); err != nil {
		t.Fatalf("read a comment whose verdict was revised: %v", err)
	}
	if err := decideFiling(ctx, st, approve, approveCommand); !errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
		t.Fatalf("approve after the verdict was revised = %v, want ErrFollowUpFilingSourceStale", err)
	}
	if err := decideFiling(ctx, st, decline, declineCommand); err != nil {
		t.Fatalf("decline a comment whose verdict was revised: %v", err)
	}
	if _, err := allocateFiling(ctx, st, proposal, "event-after-revision"); !errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
		t.Fatalf("admission after the verdict was revised = %v, want ErrFollowUpFilingSourceStale", err)
	}
}
