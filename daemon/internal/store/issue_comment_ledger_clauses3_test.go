package store_test

import (
	"context"
	"strings"
	"testing"
)

func TestLedgerIssueCommentSuccessNamesItsOperationOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := seedCommentLedger(t, ctx)
	err := tryLedger(ctx, l.st, l.first.ID, commentSuccess(40))
	if err == nil {
		t.Fatal("success without an intent was accepted")
	}
	if got := strings.Count(err.Error(), "ledger issue comment success \""+string(l.first.ID)+"\""); got != 1 {
		t.Fatalf("error %q names its operation and instance %d times, want once", err, got)
	}
}
