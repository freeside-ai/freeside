package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var checkFailureTestToken = "ghp_" + strings.Repeat("A", 36)

func codeFailure(jobs int) publish.RequiredCheckObservation {
	code := domain.CheckFailureCode
	observation := publish.RequiredCheckObservation{State: domain.RequiredCheckFailed, FailureClass: &code}
	for i := range jobs {
		observation.FailedJobs = append(observation.FailedJobs, publish.FailedCheckJob{
			ID: int64(100 + i), RunID: 7, RunAttempt: 1, Name: "daemon / job " + string(rune('a'+i)),
		})
	}
	return observation
}

func checkFailureReconciler(
	t *testing.T, st *store.Store, check *publish.RequiredCheckObservation,
	logs map[int64]string, logErrs map[int64]error,
) (*ActiveResourceReconciler, *signet.BlobStore, *[]int64) {
	t.Helper()
	blobs, err := signet.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	reconciler := externalReentryReconciler(st, staticReview(publish.PullReviewObservation{}))
	reconciler.observeCheck = func(context.Context, string, string, string) (publish.RequiredCheckObservation, error) {
		return *check, nil
	}
	var reads []int64
	reconciler.readJobLog = func(_ context.Context, repo string, jobID int64) ([]byte, error) {
		if repo != "owner/repo" {
			t.Errorf("job log read in %s, want the binding's repository", repo)
		}
		reads = append(reads, jobID)
		if err := logErrs[jobID]; err != nil {
			return nil, err
		}
		return []byte(logs[jobID]), nil
	}
	reconciler.excerpts = blobs
	return &reconciler, blobs, &reads
}

func readExcerpt(t *testing.T, blobs *signet.BlobStore, digest domain.Digest) string {
	t.Helper()
	body, err := blobs.Open(digest)
	if err != nil {
		t.Fatal(err)
	}
	excerpt, err := io.ReadAll(body)
	if err := errors.Join(err, body.Close()); err != nil {
		t.Fatal(err)
	}
	return string(excerpt)
}

func TestActiveResourceStartsCheckFailureCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-check-failure-start")
	armActiveTestSchedules(t, st, item)
	check := codeFailure(domain.MaxCheckFailureJobs + 1)
	reconciler, blobs, reads := checkFailureReconciler(t, st, &check,
		map[int64]string{100: "--- FAIL: TestThing\nexport GITHUB_TOKEN=" + checkFailureTestToken + "\n"},
		map[int64]error{101: publish.ErrJobLogTooLong, 102: publish.ErrJobLogUnavailable})

	reconcileClean(t, reconciler, "first pass")
	if got := *reads; len(got) != domain.MaxCheckFailureJobs || got[0] != 100 || got[2] != 102 {
		t.Fatalf("log reads = %v, want the first %d jobs in order", got, domain.MaxCheckFailureJobs)
	}
	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusSuperseded {
		t.Fatalf("ready item = status %s, want superseded", got.Status)
	}
	successor, queued := readReentry(t, st, *item.Subject.RunID)
	if successor == nil || !queued || successor.Origin != domain.PublicationSuccessorCheckFailure ||
		successor.Reentry == nil || successor.Reentry.BaseSHA != reentryTestBase ||
		successor.Reentry.HeadSHA != reentryTestHead || successor.ReviewRound != 2 {
		t.Fatalf("cycle = authority %+v, task queued %t; want a check_failure cycle on the head", successor, queued)
	}
	var failure domain.RequiredCheckFailure
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		failure, err = tx.GetRequiredCheckFailure(ctx, successor.RunID, successor.CheckFailureDigest)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(failure.Jobs) != domain.MaxCheckFailureJobs || failure.HeadSHA != reentryTestHead || failure.PRNumber != 450 {
		t.Fatalf("failure record = %+v, want the first %d jobs on the head", failure, domain.MaxCheckFailureJobs)
	}
	for i, job := range failure.Jobs {
		want := check.FailedJobs[i]
		if job.Name != want.Name || job.JobID != want.ID || job.WorkflowRunID != 7 || job.Attempt != 1 {
			t.Errorf("job %d = %+v, want %+v", i, job, want)
		}
	}
	screened := readExcerpt(t, blobs, failure.Jobs[0].ExcerptDigest)
	if strings.Contains(screened, checkFailureTestToken) || !strings.Contains(screened, "--- FAIL: TestThing") {
		t.Errorf("first excerpt = %q, want the failure kept and the token screened out", screened)
	}
	if got := readExcerpt(t, blobs, failure.Jobs[1].ExcerptDigest); got != tooLongJobLog {
		t.Errorf("oversized log's excerpt = %q, want %q", got, tooLongJobLog)
	}
	if got := readExcerpt(t, blobs, failure.Jobs[2].ExcerptDigest); got != unavailableJobLog {
		t.Errorf("expired log's excerpt = %q, want %q", got, unavailableJobLog)
	}
	for _, id := range publicationScheduleIDs(item.ID) {
		if schedule := readScheduleRow(t, st, id); !schedule.Status.Terminal() {
			t.Errorf("schedule %s not concluded: %s", id, schedule.Status)
		}
	}

	started := readRevision(t, st)
	reconcileClean(t, reconciler, "second pass")
	if len(*reads) != domain.MaxCheckFailureJobs || readRevision(t, st) != started {
		t.Fatalf("a pass after the cycle started read logs %v or moved the revision", *reads)
	}
}

func TestActiveResourceCheckFailureStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		class    domain.CheckFailureClass
		handBack bool
	}{
		{name: "infrastructure", class: domain.CheckFailureInfrastructure},
		{name: "other", class: domain.CheckFailureOther},
		{name: "handed back", class: domain.CheckFailureCode, handBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := schedTestStore(t)
			item := reentryReadyItem(t, st, domain.RunID("run-check-failure-"+strings.ReplaceAll(tc.name, " ", "-")))
			check := codeFailure(1)
			check.FailureClass = &tc.class
			reconciler, _, reads := checkFailureReconciler(t, st, &check, map[int64]string{100: "FAIL"}, nil)
			if tc.handBack {
				reconciler.handBackLabels = staticHandBackLabel(handBackTestLabel)
				reconciler.mergeBase = func(context.Context, string, string, string) (string, error) {
					return handBackTestMergeBase, nil
				}
				reconciler.Pull = func(context.Context, string, int) (publish.PullObservation, error) {
					observed := exactPull("open", false)
					observed.HeadSHA = reentryTestHead
					observed.Labels = []string{handBackTestLabel}
					return observed, nil
				}
			}
			reconcileClean(t, reconciler, "pass")
			if len(*reads) != 0 {
				t.Errorf("log reads = %v, want none", *reads)
			}
			if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
				t.Errorf("ready item = status %s, want open", got.Status)
			}
			assertNoReentry(t, st, *item.Subject.RunID)
		})
	}

	t.Run("project not ready", func(t *testing.T) {
		t.Parallel()
		st := schedTestStore(t)
		item := reentryReadyItem(t, st, "run-check-failure-not-ready")
		check := codeFailure(1)
		reconciler, _, reads := checkFailureReconciler(t, st, &check, map[int64]string{100: "FAIL"}, nil)
		reconciler.readinessGate = func(context.Context, *store.ReadTx, domain.ProjectID) error {
			return fmt.Errorf("fixture: %w", domain.ErrProjectNotReady)
		}
		result, err := reconciler.Reconcile(context.Background())
		if err != nil || len(result.Failures) != 1 || !errors.Is(result.Failures[0], domain.ErrProjectNotReady) {
			t.Fatalf("Reconcile = %+v, %v; want the readiness refusal alone", result, err)
		}
		if len(*reads) != 0 {
			t.Errorf("log reads = %v, want none before the project is ready", *reads)
		}
		if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
			t.Errorf("ready item = status %s, want open", got.Status)
		}
		assertNoReentry(t, st, *item.Subject.RunID)
	})

	t.Run("failed log read", func(t *testing.T) {
		t.Parallel()
		st := schedTestStore(t)
		item := reentryReadyItem(t, st, "run-check-failure-read-error")
		check := codeFailure(1)
		logErrs := map[int64]error{100: errors.New("connection reset")}
		reconciler, _, reads := checkFailureReconciler(t, st, &check, map[int64]string{100: "FAIL"}, logErrs)
		result, err := reconciler.Reconcile(context.Background())
		if err != nil || len(result.Failures) != 1 {
			t.Fatalf("Reconcile = %+v, %v; want the failed read reported", result, err)
		}
		if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
			t.Fatalf("ready item = status %s, want open", got.Status)
		}
		assertNoReentry(t, st, *item.Subject.RunID)

		delete(logErrs, 100)
		reconcileClean(t, reconciler, "retry")
		if len(*reads) != 2 {
			t.Fatalf("log reads = %v, want the retry to read again", *reads)
		}
		if successor, _ := readReentry(t, st, *item.Subject.RunID); successor == nil ||
			successor.Origin != domain.PublicationSuccessorCheckFailure {
			t.Fatalf("authority after the retry = %+v, want a check_failure cycle", successor)
		}
	})
}

func TestActiveResourceCheckFailureRecordRollsBackWithAFailedSeal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := reentryReadyItem(t, st, "run-check-failure-rollback")
	armActiveTestSchedules(t, st, item)
	check := codeFailure(1)
	reconciler, _, reads := checkFailureReconciler(t, st, &check, map[int64]string{100: "--- FAIL: TestThing\n"}, nil)
	taskKey := domain.PublicationSuccessor{RunID: *item.Subject.RunID, PredecessorItemID: item.ID}.TaskKey()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, taskKey, "conflicting-task", []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := reconciler.Reconcile(ctx)
	if err == nil && len(result.Failures) == 0 {
		t.Fatalf("Reconcile = %+v, want the seal's failure reported", result)
	}
	if len(*reads) != 1 {
		t.Fatalf("log reads = %v, want the cycle attempted", *reads)
	}
	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
		t.Fatalf("ready item = status %s, want open", got.Status)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		records, err := tx.ListDispatchedOutbox(ctx, domain.RequiredCheckFailureKind)
		if err == nil && len(records) != 0 {
			t.Errorf("failure records = %d after a failed seal, want none", len(records))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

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
