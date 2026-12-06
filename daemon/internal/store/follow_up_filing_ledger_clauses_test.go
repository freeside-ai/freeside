package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestFollowUpFilingIntentOpenRefusesAnApprovalBoundElsewhere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		forged func(l ledgerFixture, other domain.ProposalInstance, otherCommand domain.Command) (string, []any)
	}{
		{
			"a command whose card binds another instance",
			func(l ledgerFixture, other domain.ProposalInstance, otherCommand domain.Command) (string, []any) {
				return `UPDATE effect_proposal_decisions SET command_id = ?, selected_digest = ? WHERE instance_id = ?`,
					[]any{otherCommand.CommandID, other.Proposal.Digest, l.first.ID}
			},
		},
		{
			"a digest its card does not bind",
			func(l ledgerFixture, _ domain.ProposalInstance, _ domain.Command) (string, []any) {
				return `UPDATE effect_proposal_decisions SET selected_digest = ? WHERE instance_id = ?`,
					[]any{l.second.Proposal.Digest, l.first.ID}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := seedLedger(t, ctx)
			if l.first.Proposal.Digest == l.second.Proposal.Digest {
				t.Fatal("fixture filings share a digest")
			}
			other, otherCommand := openFilingCard(t, ctx, l.st, l.fx,
				l.fx.proposal(t, l.fx.input(l.fx.deferredSource())), "event-other", domain.ActionApprove)
			statement, args := tc.forged(l, other, otherCommand)
			l.raw(t, func(raw *sql.DB) {
				result, err := raw.Exec(statement, args...)
				if err != nil {
					t.Fatal(err)
				}
				if changed, err := result.RowsAffected(); err != nil || changed != 1 {
					t.Fatalf("forged decision changed %d rows, %v", changed, err)
				}
			})
			if err := tryLedger(ctx, l.st, l.first.ID, ledgerOpen); !errors.Is(err, store.ErrRowInconsistent) {
				t.Fatalf("open over %s: error = %v, want %v", tc.name, err, store.ErrRowInconsistent)
			}
		})
	}
}

func TestLedgerFollowUpFilingSuccessNamesItsOperationOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedLedger(t, ctx)
	err := tryLedger(ctx, l.st, l.first.ID, ledgerSuccess(40))
	if err == nil {
		t.Fatal("success without an intent was accepted")
	}
	if got := strings.Count(err.Error(), "ledger follow-up filing success"); got != 1 {
		t.Fatalf("error %q names its operation %d times, want once", err, got)
	}
}
