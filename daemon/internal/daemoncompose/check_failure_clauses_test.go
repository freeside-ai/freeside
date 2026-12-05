package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestActiveResourceNamesAnEmptyJobLogAsEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-check-failure-empty-log")
	check := codeFailure(1)
	reconciler, blobs, _ := checkFailureReconciler(t, st, &check, map[int64]string{100: " \n\t\n"}, nil)
	reconcileClean(t, reconciler, "pass")
	successor, _ := readReentry(t, st, *item.Subject.RunID)
	if successor == nil {
		t.Fatal("an empty job log started no cycle")
	}
	var failure domain.RequiredCheckFailure
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		failure, err = tx.GetRequiredCheckFailure(ctx, successor.RunID, successor.CheckFailureDigest)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := readExcerpt(t, blobs, failure.Jobs[0].ExcerptDigest); got != emptyJobLog {
		t.Fatalf("empty log's excerpt = %q, want %q", got, emptyJobLog)
	}
}

func TestActiveResourceCheckFailureRechecksReadinessInTheSealTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-check-failure-recheck")
	check := codeFailure(1)
	reconciler, _, reads := checkFailureReconciler(t, st, &check, map[int64]string{100: "FAIL"}, nil)
	logRead := false
	reconciler.readinessGate = func(context.Context, *store.ReadTx, domain.ProjectID) error {
		if logRead {
			return fmt.Errorf("fixture: %w", domain.ErrProjectNotReady)
		}
		return nil
	}
	read := reconciler.readJobLog
	reconciler.readJobLog = func(ctx context.Context, repo string, jobID int64) ([]byte, error) {
		logRead = true
		return read(ctx, repo, jobID)
	}
	result, err := reconciler.Reconcile(ctx)
	if err != nil || len(result.Failures) != 1 || !errors.Is(result.Failures[0], domain.ErrProjectNotReady) {
		t.Fatalf("Reconcile = %+v, %v; want the write readiness refusal", result, err)
	}
	if len(*reads) != 1 {
		t.Fatalf("log reads = %v, want the probe to have found the cycle due", *reads)
	}
	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
		t.Fatalf("ready item = status %s, want open", got.Status)
	}
	assertNoReentry(t, st, *item.Subject.RunID)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		records, err := tx.ListDispatchedOutbox(ctx, domain.RequiredCheckFailureKind)
		if err == nil && len(records) != 0 {
			t.Errorf("failure records = %d after the refusal, want none", len(records))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
