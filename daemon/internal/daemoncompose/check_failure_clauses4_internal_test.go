package daemoncompose

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestCheckFailureJobDigestAddressesTheWholeScreenedLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-check-failure-digest")
	armActiveTestSchedules(t, st, item)
	check := codeFailure(1)
	log := "##[group]Run go test\n--- FAIL: TestThing\nexport GITHUB_TOKEN=" + checkFailureTestToken + "\nFAIL\tpkg\n"
	reconciler, blobs, _ := checkFailureReconciler(t, st, &check, map[int64]string{100: log}, nil)

	reconcileClean(t, reconciler, "first pass")
	successor, _ := readReentry(t, st, *item.Subject.RunID)
	if successor == nil {
		t.Fatal("no check_failure cycle started")
	}
	var failure domain.RequiredCheckFailure
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		failure, err = tx.GetRequiredCheckFailure(ctx, successor.RunID, successor.CheckFailureDigest)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := domain.ScreenCheckFailureExcerpt([]byte(log))
	wantDigest := domain.Digest(contentaddr.Sum([]byte(want)))
	if len(failure.Jobs) != 1 || failure.Jobs[0].ExcerptDigest != wantDigest {
		t.Fatalf("failure jobs = %+v, want one job whose digest is %s", failure.Jobs, wantDigest)
	}
	if got := readExcerpt(t, blobs, wantDigest); got != want {
		t.Fatalf("stored excerpt = %q, want the whole screened log %q", got, want)
	}
}
