package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func commentOpen(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
	_, err := tx.OpenIssueCommentIntent(ctx, id, ledgerAt)
	return err
}

func commentSet(ids ...int64) ledgerOp {
	return func(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
		_, err := tx.RecordIssueCommentPreDispatch(ctx, id, ids, ledgerBotUserID, ledgerAt.Add(time.Minute))
		return err
	}
}

func commentAttempt(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
	_, err := tx.StartIssueCommentAttempt(ctx, id, ledgerAt.Add(2*time.Minute))
	return err
}

func commentResponse(class domain.FollowUpFilingResponseClass) ledgerOp {
	return func(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
		_, err := tx.RecordIssueCommentResponse(ctx, id, class, ledgerAt.Add(3*time.Minute))
		return err
	}
}

func commentSuccess(commentID int64) ledgerOp {
	return func(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
		_, err := tx.LedgerIssueCommentSuccess(ctx, id, commentID, ledgerAt.Add(4*time.Minute))
		return err
	}
}

func commentAdopt(commentID int64) ledgerOp {
	return func(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
		_, err := tx.AdoptIssueCommentCandidate(ctx, id, commentID, ledgerAt.Add(4*time.Minute))
		return err
	}
}

func commentRefuse(reason domain.FollowUpFilingRefusalReason) ledgerOp {
	return func(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
		_, err := tx.RefuseIssueComment(ctx, id, reason, ledgerAt.Add(4*time.Minute))
		return err
	}
}

func commentAmbiguous(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
	_, err := tx.RecordIssueCommentAmbiguous(ctx, id, ledgerAt.Add(4*time.Minute))
	return err
}

var (
	commentTransient = commentResponse(domain.FollowUpFilingResponseTransientRejection)
	commentDefinite  = commentResponse(domain.FollowUpFilingResponseDefiniteRejection)
	commentUnproven  = commentResponse(domain.FollowUpFilingResponseUnproven)
)

func commentIntent(
	ctx context.Context, st *store.Store, id domain.ProposalInstanceID,
) (domain.IssueCommentIntent, error) {
	return readLedger(ctx, st, func(tx *store.ReadTx) (domain.IssueCommentIntent, error) {
		return tx.GetIssueCommentIntent(ctx, id)
	})
}

func postedComment(
	ctx context.Context, st *store.Store, commentID int64,
) (*domain.PostedIssueComment, error) {
	return readLedger(ctx, st, func(tx *store.ReadTx) (*domain.PostedIssueComment, error) {
		return tx.PostedIssueComment(ctx, 123, commentID)
	})
}

type commentLedgerFixture struct {
	ledgerFixture
	proposal domain.EffectProposal
}

func seedCommentLedger(t *testing.T, ctx context.Context) commentLedgerFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	st := storetest.Open(t, path, store.Options{})
	fx := seedFiling(t, ctx, st, "project-comment")
	proposal := fx.commentProposal(t, seedComment(t, ctx, st, fx))
	approve := func(event string) domain.ProposalInstance {
		instance, command := openFilingCard(t, ctx, st, fx, proposal, event, domain.ActionApprove)
		if err := decideFiling(ctx, st, instance, command); err != nil {
			t.Fatalf("approve comment %q: %v", event, err)
		}
		return instance
	}
	return commentLedgerFixture{
		ledgerFixture: ledgerFixture{
			path: path, st: st, fx: fx, first: approve("event-first"), second: approve("event-second"),
		},
		proposal: proposal,
	}
}

func (l *commentLedgerFixture) tamperComment(t *testing.T, statements ...string) {
	t.Helper()
	l.raw(t, func(raw *sql.DB) {
		triggers, err := raw.Query(`SELECT name FROM sqlite_master
			WHERE type = 'trigger' AND tbl_name IN
				('issue_comment_intents', 'issue_comment_attempts', 'posted_issue_comments')`)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for triggers.Next() {
			var name string
			if err := triggers.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		if err := errors.Join(triggers.Err(), triggers.Close()); err != nil {
			t.Fatal(err)
		}
		if len(names) != 7 {
			t.Fatalf("comment ledger triggers = %v, want seven", names)
		}
		for _, name := range names {
			if _, err := raw.Exec(`DROP TRIGGER "` + name + `"`); err != nil {
				t.Fatal(err)
			}
		}
		for _, statement := range statements {
			result, err := raw.Exec(statement)
			if err != nil {
				t.Fatalf("tamper %q: %v", statement, err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("tamper %q changed %d rows, %v", statement, changed, err)
			}
		}
	})
}

func TestIssueCommentIntentOnePerIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen)
	intent, err := commentIntent(ctx, l.st, l.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if intent.RepositoryID != 123 || intent.IssueNumber != 41 || intent.PreDispatch != nil || len(intent.Attempts) != 0 {
		t.Fatalf("opened intent = %+v", intent)
	}
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen)
	if err := tryLedger(ctx, l.st, l.second.ID, commentOpen); !errors.Is(err, domain.ErrIssueCommentIssueBusy) {
		t.Fatalf("second outstanding intent on the issue = %v, want ErrIssueCommentIssueBusy", err)
	}
	mustLedger(t, ctx, l.st, l.first.ID, commentSet(), commentAttempt, commentDefinite,
		commentRefuse(domain.FollowUpFilingRefusalDefiniteRejection))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen)
}

func TestIssueCommentIntentOpenRequiresApprovedComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	undecided, _ := openFilingCard(t, ctx, l.st, l.fx, l.proposal, "event-undecided", domain.ActionApprove)
	declined, declineCommand := openFilingCard(t, ctx, l.st, l.fx, l.proposal, "event-declined", domain.ActionDecline)
	if err := decideFiling(ctx, l.st, declined, declineCommand); err != nil {
		t.Fatal(err)
	}
	filing := approvedFiling(t, ctx, l.st, l.fx, l.fx.deferredSource(), "event-filing")
	for name, id := range map[string]domain.ProposalInstanceID{
		"undecided": undecided.ID, "declined": declined.ID, "filing": filing.ID,
	} {
		if err := tryLedger(ctx, l.st, id, commentOpen); !errors.Is(err, domain.ErrIssueCommentNotApproved) {
			t.Errorf("%s: open = %v, want ErrIssueCommentNotApproved", name, err)
		}
	}
}

func TestIssueCommentLedgerSuccessAndAdoption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt, commentSuccess(900))
	posted, err := postedComment(ctx, l.st, 900)
	if err != nil || posted == nil || posted.InstanceID != l.first.ID || posted.IssueNumber != 41 {
		t.Fatalf("posted comment = %+v, %v", posted, err)
	}
	forInstance, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.PostedIssueComment, error) {
		return tx.PostedIssueCommentForInstance(ctx, l.first.ID)
	})
	if err != nil || forInstance == nil || *forInstance != *posted {
		t.Fatalf("posted comment for instance = %+v, %v", forInstance, err)
	}

	mustLedger(t, ctx, l.st, l.second.ID, commentOpen, commentSet(500, 900), commentAttempt, commentUnproven)
	if err := tryLedger(ctx, l.st, l.second.ID, commentAdopt(500)); !errors.Is(err, domain.ErrIssueCommentAdoptionRefused) {
		t.Fatalf("adopt a pre-dispatch comment = %v, want ErrIssueCommentAdoptionRefused", err)
	}
	if err := tryLedger(ctx, l.st, l.second.ID, commentStartAgain); !errors.Is(err, domain.ErrIssueCommentCreateUnproven) {
		t.Fatalf("retry after an unproven attempt = %v, want ErrIssueCommentCreateUnproven", err)
	}
	mustLedger(t, ctx, l.st, l.second.ID, commentAdopt(901))

	third := l.approve(t, ctx, "event-third")
	mustLedger(t, ctx, l.st, third.ID, commentOpen, commentSet(500, 900, 901), commentAttempt, commentUnproven)
	if err := tryLedger(ctx, l.st, third.ID, commentAdopt(900)); !errors.Is(err, domain.ErrIssueCommentAdoptionRefused) {
		t.Fatalf("adopt a comment in the set = %v, want ErrIssueCommentAdoptionRefused", err)
	}
	mustLedger(t, ctx, l.st, third.ID, commentAmbiguous)
	fourth := l.approve(t, ctx, "event-fourth")
	mustLedger(t, ctx, l.st, fourth.ID, commentOpen, commentSet(500, 900, 901), commentAttempt, commentUnproven)
	if err := tryLedger(ctx, l.st, fourth.ID, commentAdopt(950)); !errors.Is(err, domain.ErrIssueCommentAdoptionRefused) {
		t.Fatalf("adopt on an issue with an ambiguous outcome = %v, want ErrIssueCommentAdoptionRefused", err)
	}
	ambiguous, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (bool, error) {
		return tx.IssueCommentIssueAmbiguous(ctx, 123, 41)
	})
	if err != nil || !ambiguous {
		t.Fatalf("issue ambiguity = %v, %v", ambiguous, err)
	}
}

func commentStartAgain(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
	_, err := tx.StartIssueCommentAttempt(ctx, id, ledgerAt.Add(5*time.Minute))
	return err
}

func (l *commentLedgerFixture) approve(t *testing.T, ctx context.Context, event string) domain.ProposalInstance {
	t.Helper()
	instance, command := openFilingCard(t, ctx, l.st, l.fx, l.proposal, event, domain.ActionApprove)
	if err := decideFiling(ctx, l.st, instance, command); err != nil {
		t.Fatalf("approve comment %q: %v", event, err)
	}
	return instance
}

func TestIssueCommentLedgerIDIsLedgeredOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentSuccess(900))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen, commentSet(), commentAttempt)
	if err := tryLedger(ctx, l.st, l.second.ID, commentSuccess(900)); !errors.Is(err, domain.ErrIssueCommentLedgered) {
		t.Fatalf("success naming a ledgered comment = %v, want ErrIssueCommentLedgered", err)
	}
	mustLedger(t, ctx, l.st, l.second.ID, commentUnproven)
	if err := tryLedger(ctx, l.st, l.second.ID, commentAdopt(900)); !errors.Is(err, domain.ErrIssueCommentLedgered) {
		t.Fatalf("adoption of a ledgered comment = %v, want ErrIssueCommentLedgered", err)
	}
}

func TestIssueCommentLedgerRowsAreAppendOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt, commentSuccess(900))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen)
	l.raw(t, func(raw *sql.DB) {
		for _, statement := range []string{
			`UPDATE posted_issue_comments SET issue_number = 7`,
			`DELETE FROM posted_issue_comments`,
			`DELETE FROM issue_comment_attempts`,
			`DELETE FROM issue_comment_intents`,
			`UPDATE issue_comment_intents SET outcome = NULL, resolved_at = NULL WHERE outcome IS NOT NULL`,
			`UPDATE issue_comment_intents SET issue_number = 7 WHERE outcome IS NULL`,
			`UPDATE issue_comment_attempts SET response_comment_id = 901`,
		} {
			if _, err := raw.Exec(statement); err == nil {
				t.Errorf("%q succeeded", statement)
			}
		}
	})
}

func TestIssueCommentReconstructionFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name      string
		statement string
		read      func(context.Context, commentLedgerFixture) error
	}{
		{
			"intent names another issue", `UPDATE issue_comment_intents SET issue_number = 7`,
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := commentIntent(ctx, l.st, l.first.ID)
				return err
			},
		},
		{
			"posted row lost", `DELETE FROM posted_issue_comments`,
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.PostedIssueComment, error) {
					return tx.PostedIssueCommentForInstance(ctx, l.first.ID)
				})
				return err
			},
		},
		{
			"posted row names another comment", `UPDATE posted_issue_comments
			SET comment_id = 901, body = json_set(body, '$.comment_id', 901)`,
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := postedComment(ctx, l.st, 901)
				return err
			},
		},
		{
			"posted row key disagrees with its body", `UPDATE posted_issue_comments SET issue_number = 7`,
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := postedComment(ctx, l.st, 900)
				return err
			},
		},
		{
			"success response names a pre-dispatch comment", `UPDATE issue_comment_attempts SET response_comment_id = 500`,
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := commentIntent(ctx, l.st, l.first.ID)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := seedCommentLedger(t, ctx)
			mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt, commentSuccess(900))
			l.tamperComment(t, tc.statement)
			if err := tc.read(ctx, l); err == nil {
				t.Fatal("tampered ledger read succeeded")
			}
		})
	}
}

func TestIssueCommentLedgerSurvivesPlaintextRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt, commentSuccess(900))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen, commentSet(500, 900), commentAttempt, commentTransient,
		commentAttempt)
	read := func() (intents [2]domain.IssueCommentIntent, posted *domain.PostedIssueComment) {
		t.Helper()
		for index, id := range []domain.ProposalInstanceID{l.first.ID, l.second.ID} {
			intent, err := commentIntent(ctx, l.st, id)
			if err != nil {
				t.Fatal(err)
			}
			intents[index] = intent
		}
		posted, err := postedComment(ctx, l.st, 900)
		if err != nil || posted == nil {
			t.Fatalf("posted comment = %+v, %v", posted, err)
		}
		return intents, posted
	}
	wantIntents, wantPosted := read()

	checkpoint := filepath.Join(t.TempDir(), "comment-checkpoint.db")
	if err := l.st.Checkpoint(ctx, checkpoint); err != nil {
		t.Fatal(err)
	}
	mustLedger(t, ctx, l.st, l.second.ID, commentUnproven, commentAdopt(901))
	if _, err := l.st.Restore(ctx, checkpoint); err != nil {
		t.Fatalf("restore over a non-empty ledger: %v", err)
	}

	gotIntents, gotPosted := read()
	if !reflect.DeepEqual(gotIntents, wantIntents) || *gotPosted != *wantPosted {
		t.Fatalf("restored ledger = %+v, %+v; want %+v, %+v", gotIntents, gotPosted, wantIntents, wantPosted)
	}
	if later, err := postedComment(ctx, l.st, 901); err != nil || later != nil {
		t.Fatalf("a row ledgered after the checkpoint survived the restore: %+v, %v", later, err)
	}
	l.raw(t, func(raw *sql.DB) {
		for _, statement := range []string{
			`DELETE FROM posted_issue_comments`, `DELETE FROM issue_comment_attempts`,
			`DELETE FROM issue_comment_intents`,
		} {
			if _, err := raw.Exec(statement); err == nil {
				t.Errorf("%q succeeded: the restore lost a delete guard", statement)
			}
		}
	})
}

func TestPostedIssueCommentRowGolden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500), commentAttempt, commentSuccess(900))
	posted, err := postedComment(ctx, l.st, 900)
	if err != nil || posted == nil {
		t.Fatalf("posted comment = %+v, %v", posted, err)
	}
	fixed := *posted
	fixed.InstanceID = "proposal-fixed"
	golden.Assert(t, "posted_issue_comment", marshalIndent(t, fixed))
}

func TestRunPostsMayHaveCreatedCountsFilingsAndComments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	filing := approvedFiling(t, ctx, l.st, l.fx, l.fx.deferredSource(), "event-filing")
	count := func(exclude domain.ProposalInstanceID) int {
		t.Helper()
		n, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (int, error) {
			return tx.RunPostsMayHaveCreated(ctx, l.fx.handle, exclude)
		})
		if err != nil {
			t.Fatalf("RunPostsMayHaveCreated: %v", err)
		}
		return n
	}
	const nobody = domain.ProposalInstanceID("nobody")
	if got := count(nobody); got != 0 {
		t.Fatalf("count with no intents = %d, want 0", got)
	}
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt)
	if got, self := count(nobody), count(l.first.ID); got != 1 || self != 0 {
		t.Fatalf("after a dispatched comment: count = %d, own = %d, want 1 and 0", got, self)
	}
	mustLedger(t, ctx, l.st, filing.ID, ledgerOpen, ledgerSet(), ledgerAttempt, ledgerDefinite,
		ledgerRefuse(domain.FollowUpFilingRefusalDefiniteRejection))
	if got := count(nobody); got != 1 {
		t.Fatalf("after a rejected filing: count = %d, want 1", got)
	}
	mustLedger(t, ctx, l.st, l.first.ID, commentSuccess(900))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen, commentSet(), commentAttempt, commentUnproven, commentAmbiguous)
	if got, self := count(nobody), count(l.second.ID); got != 2 || self != 1 {
		t.Fatalf("after a posted and an ambiguous comment: count = %d, own = %d, want 2 and 1", got, self)
	}
}

func TestIssueCommentIssueStateIsPerIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentUnproven, commentAmbiguous)
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen)
	for _, other := range []struct {
		repositoryID int64
		issue        int
	}{{123, 42}, {124, 41}} {
		ambiguous, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (bool, error) {
			return tx.IssueCommentIssueAmbiguous(ctx, other.repositoryID, other.issue)
		})
		if err != nil || ambiguous {
			t.Errorf("ambiguity on issue %d in %d = %v, %v; want false", other.issue, other.repositoryID, ambiguous, err)
		}
		outstanding, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.IssueCommentIntent, error) {
			return tx.OutstandingIssueCommentIntent(ctx, other.repositoryID, other.issue)
		})
		if err != nil || outstanding != nil {
			t.Errorf("outstanding on issue %d in %d = %+v, %v; want nil", other.issue, other.repositoryID, outstanding, err)
		}
	}
}

func TestIssueCommentIntentRepeatOpenReturnsTheResolvedIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentDefinite,
		commentRefuse(domain.FollowUpFilingRefusalDefiniteRejection))
	var reopened domain.IssueCommentIntent
	mustLedger(t, ctx, l.st, l.first.ID, func(ctx context.Context, tx *store.InternalTx, id domain.ProposalInstanceID) error {
		var err error
		reopened, err = tx.OpenIssueCommentIntent(ctx, id, ledgerAt.Add(time.Hour))
		return err
	})
	if reopened.Terminal == nil || reopened.Terminal.Outcome != domain.FollowUpFilingRefused || !reopened.OpenedAt.Equal(ledgerAt) {
		t.Fatalf("repeat open = %+v, want the refused intent unchanged", reopened)
	}
}

func declineDecision(id domain.ProposalInstanceID) string {
	return `UPDATE effect_proposal_decisions SET action = 'decline', selected_digest = NULL
		WHERE instance_id = '` + string(id) + `'`
}

func TestIssueCommentLedgerRowsWhoseApprovalIsGoneAreInconsistent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentSuccess(900))
	l.raw(t, func(raw *sql.DB) {
		if _, err := raw.Exec(declineDecision(l.first.ID)); err != nil {
			t.Fatal(err)
		}
	})
	reads := map[string]func() error{
		"intent": func() error { _, err := commentIntent(ctx, l.st, l.first.ID); return err },
		"posted comment": func() error {
			_, err := postedComment(ctx, l.st, 900)
			return err
		},
		"posted comment for instance": func() error {
			_, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.PostedIssueComment, error) {
				return tx.PostedIssueCommentForInstance(ctx, l.first.ID)
			})
			return err
		},
	}
	for name, read := range reads {
		err := read()
		if !errors.Is(err, store.ErrRowInconsistent) || errors.Is(err, store.ErrNotFound) ||
			errors.Is(err, domain.ErrIssueCommentNotApproved) {
			t.Errorf("%s with its decision declined = %v, want only ErrRowInconsistent", name, err)
		}
	}
}

func TestOutstandingIssueCommentIntentFailsOnAnUnreadableResolvedIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentDefinite,
		commentRefuse(domain.FollowUpFilingRefusalDefiniteRejection))
	l.raw(t, func(raw *sql.DB) {
		if _, err := raw.Exec(declineDecision(l.first.ID)); err != nil {
			t.Fatal(err)
		}
	})
	outstanding, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.IssueCommentIntent, error) {
		return tx.OutstandingIssueCommentIntent(ctx, 123, 41)
	})
	if !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("outstanding beside an unreadable intent = %+v, %v; want ErrRowInconsistent", outstanding, err)
	}
	if err := tryLedger(ctx, l.st, l.second.ID, commentOpen); err == nil {
		t.Fatal("opened an intent on an issue whose other intent does not read")
	}
}

func TestIssueCommentPreDispatchColumnMustBeCanonical(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(500))
	l.tamperComment(t, `UPDATE issue_comment_intents SET pre_dispatch_comment_ids = '[ 500]'`)
	if _, err := commentIntent(ctx, l.st, l.first.ID); !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("non-canonical pre-dispatch ids = %v, want ErrRowInconsistent", err)
	}
}

func TestPostedIssueCommentKeyColumnsMustMatchItsBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name      string
		statement func(commentLedgerFixture) string
		read      func(context.Context, commentLedgerFixture) error
	}{
		{
			"repository", func(commentLedgerFixture) string { return `UPDATE posted_issue_comments SET repository_id = 124` },
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (*domain.PostedIssueComment, error) {
					return tx.PostedIssueComment(ctx, 124, 900)
				})
				return err
			},
		},
		{
			"comment", func(commentLedgerFixture) string { return `UPDATE posted_issue_comments SET comment_id = 901` },
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := postedComment(ctx, l.st, 901)
				return err
			},
		},
		{
			"instance", func(l commentLedgerFixture) string {
				return `UPDATE posted_issue_comments SET instance_id = '` + string(l.second.ID) + `'`
			},
			func(ctx context.Context, l commentLedgerFixture) error {
				_, err := postedComment(ctx, l.st, 900)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := seedCommentLedger(t, ctx)
			mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentSuccess(900))
			mustLedger(t, ctx, l.st, l.second.ID, commentOpen)
			l.tamperComment(t, tc.statement(l))
			if err := tc.read(ctx, l); !errors.Is(err, store.ErrRowInconsistent) {
				t.Fatalf("posted row whose %s column disagrees with its body = %v, want ErrRowInconsistent", tc.name, err)
			}
		})
	}
}

func TestIssueCommentPostedRowBesideAnUnresolvedIntentIsInconsistent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentSuccess(900))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen, commentSet(), commentAttempt, commentUnproven)
	second := string(l.second.ID)
	l.tamperComment(t, `INSERT INTO posted_issue_comments (repository_id, comment_id, issue_number, instance_id, body)
		SELECT repository_id, 901, issue_number, '`+second+`',
			json_set(body, '$.comment_id', 901, '$.instance_id', '`+second+`')
		FROM posted_issue_comments`)
	if _, err := commentIntent(ctx, l.st, l.second.ID); !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("unresolved intent with a posted row = %v, want ErrRowInconsistent", err)
	}
}

func TestRunPostsMayHaveCreatedFailsOnAnUnreadableIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt)
	l.raw(t, func(raw *sql.DB) {
		if _, err := raw.Exec(declineDecision(l.first.ID)); err != nil {
			t.Fatal(err)
		}
	})
	n, err := readLedger(ctx, l.st, func(tx *store.ReadTx) (int, error) {
		return tx.RunPostsMayHaveCreated(ctx, l.fx.handle, "nobody")
	})
	if err == nil {
		t.Fatalf("count over an unreadable intent = %d, want an error", n)
	}
}

func TestIssueCommentHumanApprovalMustBindItsCommandAndDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name   string
		tamper func(*testing.T, *commentLedgerFixture)
	}{
		{"another digest", func(t *testing.T, l *commentLedgerFixture) {
			l.tamperComment(t, `UPDATE effect_proposal_decisions SET selected_digest = 'sha256:`+
				strings.Repeat("c", 64)+`' WHERE instance_id = '`+string(l.first.ID)+`'`)
		}},
		{"another instance's command", func(t *testing.T, l *commentLedgerFixture) {
			var command string
			l.raw(t, func(raw *sql.DB) {
				if err := raw.QueryRow(`SELECT command_id FROM effect_proposal_decisions WHERE instance_id = ?`,
					string(l.second.ID)).Scan(&command); err != nil {
					t.Fatal(err)
				}
			})
			l.tamperComment(t,
				`DELETE FROM effect_proposal_decisions WHERE instance_id = '`+string(l.second.ID)+`'`,
				`UPDATE effect_proposal_decisions SET command_id = '`+command+`' WHERE instance_id = '`+string(l.first.ID)+`'`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := seedCommentLedger(t, ctx)
			tc.tamper(t, &l)
			if _, err := approvedComment(ctx, l.st, l.first.ID); !errors.Is(err, store.ErrRowInconsistent) {
				t.Fatalf("approval re-tie with %s = %v, want ErrRowInconsistent", tc.name, err)
			}
		})
	}
}

func TestIssueCommentAttemptsReadBackInOrdinalOrderWithTheirResponseClass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentTransient,
		commentAttempt, commentDefinite, commentRefuse(domain.FollowUpFilingRefusalDefiniteRejection))
	mustLedger(t, ctx, l.st, l.second.ID, commentOpen, commentSet(), commentAttempt, commentUnproven)
	want := map[domain.ProposalInstanceID][]domain.FollowUpFilingResponseClass{
		l.first.ID:  {domain.FollowUpFilingResponseTransientRejection, domain.FollowUpFilingResponseDefiniteRejection},
		l.second.ID: {domain.FollowUpFilingResponseUnproven},
	}
	for id, classes := range want {
		intent, err := commentIntent(ctx, l.st, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(intent.Attempts) != len(classes) {
			t.Fatalf("intent %s attempts = %+v, want %d", id, intent.Attempts, len(classes))
		}
		for index, attempt := range intent.Attempts {
			if attempt.Ordinal != index+1 || attempt.Response == nil || attempt.Response.Class != classes[index] {
				t.Errorf("intent %s attempt %d = %+v, want ordinal %d answered %s",
					id, index, attempt, index+1, classes[index])
			}
		}
	}
	refused, err := commentIntent(ctx, l.st, l.first.ID)
	if err != nil || refused.Terminal == nil || refused.Terminal.Outcome != domain.FollowUpFilingRefused ||
		refused.Terminal.Reason == nil || *refused.Terminal.Reason != domain.FollowUpFilingRefusalDefiniteRejection {
		t.Fatalf("refused intent terminal = %+v, %v; want refused for its definite rejection", refused.Terminal, err)
	}
}

func TestApprovedIssueCommentByAPersonCarriesItsBodyAndSubject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	approved, err := approvedComment(ctx, l.st, l.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.ByPolicy || approved.RepositoryID != 123 || approved.IssueNumber != 41 ||
		!reflect.DeepEqual(approved.Body, l.proposal.CommentProposal.Body) ||
		approved.Handle != l.proposal.CommentProposal.SubjectHandle {
		t.Fatalf("approved comment = %+v, want the person-approved proposal's target, body, and subject", approved)
	}
}

func TestIssueCommentRefusalNeedsAReasonTheLastAttemptSupports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	mustLedger(t, ctx, l.st, l.first.ID, commentOpen, commentSet(), commentAttempt, commentUnproven)
	if err := tryLedger(ctx, l.st, l.first.ID, commentRefuse(domain.FollowUpFilingRefusalDefiniteRejection)); !errors.Is(err, domain.ErrIssueCommentOutcomeRefused) {
		t.Fatalf("definite refusal after an unproven attempt = %v, want ErrIssueCommentOutcomeRefused", err)
	}
	if intent, err := commentIntent(ctx, l.st, l.first.ID); err != nil || intent.Terminal != nil {
		t.Fatalf("intent after a refused refusal = %+v, %v; want it still outstanding", intent.Terminal, err)
	}
}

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
