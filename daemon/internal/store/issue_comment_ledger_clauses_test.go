package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestIssueCommentIntentOpenRefusesAStoredProposalOffItsSearchRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	forged := forgeComment(t, l.proposal, func(c *domain.IssueCommentParameters) { c.IssueNumber = 7 })
	stored := l.first
	stored.Proposal = forged
	body, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	l.raw(t, func(raw *sql.DB) {
		result, err := raw.Exec(`UPDATE effect_proposal_instances SET content_digest = ?, body = ?
			WHERE instance_id = ?`, forged.Digest, string(body), l.first.ID)
		if err != nil {
			t.Fatalf("tamper: %v", err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatalf("tamper changed %d rows, %v", changed, err)
		}
	})
	if err := tryLedger(ctx, l.st, l.first.ID, commentOpen); !errors.Is(err, domain.ErrIssueCommentTargetMismatch) {
		t.Fatalf("open over a proposal off its search record = %v, want ErrIssueCommentTargetMismatch", err)
	}
	if _, err := commentIntent(ctx, l.st, l.first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("intent after the refused open = %v, want ErrNotFound", err)
	}
}

func TestIssueCommentAdoptionRefusesAnIntentWithNoDispatchedAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500))
	if err := tryLedger(ctx, l.st, l.first.ID, commentAdopt(901)); !errors.Is(err, domain.ErrIssueCommentAdoptionRefused) {
		t.Fatalf("adopt before any attempt = %v, want ErrIssueCommentAdoptionRefused", err)
	}
}

func TestIssueCommentLedgerSuccessRecordsTheResponseAndTheLedgeredOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt, commentSuccess(900))
	intent, err := commentIntent(ctx, l.st, l.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(intent.Attempts) != 1 {
		t.Fatalf("attempts = %d, want 1", len(intent.Attempts))
	}
	response := intent.Attempts[0].Response
	if response == nil || response.Class != domain.FollowUpFilingResponseSuccess ||
		response.CommentID == nil || *response.CommentID != 900 {
		t.Fatalf("stored response = %+v, want success naming comment 900", response)
	}
	if intent.Terminal == nil || intent.Terminal.Outcome != domain.FollowUpFilingLedgered {
		t.Fatalf("stored terminal = %+v, want ledgered", intent.Terminal)
	}
	if posted, err := postedComment(ctx, l.st, 900); err != nil || posted == nil {
		t.Fatalf("posted comment = %+v, %v", posted, err)
	}
}

func TestIssueCommentTransitionRegatesTheStoredIntentBeforeWriting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen)
	l.raw(t, func(raw *sql.DB) {
		if _, err := raw.Exec(declineDecision(l.first.ID)); err != nil {
			t.Fatal(err)
		}
	})
	if err := tryLedger(ctx, l.st, l.first.ID, commentSet(500)); !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("pre-dispatch set over an intent whose approval is gone = %v, want ErrRowInconsistent", err)
	}
}

func TestPostedIssueCommentForInstanceIsNilWhileTheIntentIsOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt)
	posted, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.PostedIssueComment, error) {
		return tx.PostedIssueCommentForInstance(ctx, l.first.ID)
	})
	if err != nil || posted != nil {
		t.Fatalf("posted comment for an open intent = %+v, %v, want nil, nil", posted, err)
	}
}

func TestPostedIssueCommentBodyMustValidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentSuccess(900))
	l.tamperComment(t, `UPDATE posted_issue_comments
		SET body = json_set(body, '$.ledgered_at', '0001-01-01T00:00:00Z')`)
	if _, err := postedComment(ctx, l.st, 900); !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("posted row with a zero ledgered_at = %v, want ErrRowInconsistent", err)
	}
}
