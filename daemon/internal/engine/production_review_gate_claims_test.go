package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type productionReviewGateClaimsAbortSource struct {
	exec.ReviewSource
	err error
}

func (s productionReviewGateClaimsAbortSource) AbortRecoveredReview(context.Context, domain.InvocationID) error {
	return s.err
}

func TestReviewRetryDelayDoublesAndCapsAtRoundNine(t *testing.T) {
	t.Parallel()
	for round, want := range map[int]time.Duration{
		1: time.Second, 2: 2 * time.Second, 9: 256 * time.Second, 10: 256 * time.Second, 40: 256 * time.Second,
	} {
		if got := reviewRetryDelay(round); got != want {
			t.Errorf("reviewRetryDelay(%d) = %v, want %v", round, got, want)
		}
	}
}

func TestAbortRecoveredReviewOfAnUnknownInvocationIsDone(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{reviewSource: productionReviewGateClaimsAbortSource{
		err: exec.ErrUnknownInvocation,
	}}
	if err := w.abortRecoveredReview(t.Context(), "review-unknown"); err != nil {
		t.Fatalf("abort of an unknown invocation = %v, want nothing to end", err)
	}
}

func TestRecordReviewRequestAdoptsAPreMigrationCodexRequest(t *testing.T) {
	t.Parallel()
	e, run, attempt := usageEngineFixture(t, true)
	st := e.store
	id := attempt.InvocationID
	first := time.Date(2026, 10, 20, 15, 0, 0, 0, time.UTC)
	request := exec.ReviewRequest{
		RunID: run.ID, Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), RequestedAt: first,
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	damaged := domain.InvocationID("review-damaged-journal")
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordCodexReviewRequest(t.Context(), string(id), body); err != nil {
			return err
		}
		return tx.RecordCodexReviewRequest(t.Context(), string(damaged), []byte(`{"retained":"request"}`))
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st}
	replayed := request
	replayed.RequestedAt = first.Add(time.Hour)
	if err := w.recordReviewRequest(t.Context(), id, replayed); err != nil {
		t.Fatal(err)
	}
	var recorded domain.ReviewRequestRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetReviewRequest(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !recorded.RequestedAt.Equal(first) {
		t.Fatalf("recorded request at %v, want the journal's first attempt %v", recorded.RequestedAt, first)
	}

	broken := request
	broken.Round = 2
	if err := w.recordReviewRequest(t.Context(), damaged, broken); err == nil {
		t.Fatal("a damaged provider journal row was treated as a new request")
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetReviewRequest(t.Context(), damaged)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("damaged journal recorded a request: %v", err)
	}
}

func TestEnsureReviewAdmissionRefusesAResolverAnswerForAnotherInvocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	runID := domain.RunID("run-review-resolver")
	run := domain.Run{ID: runID, ProjectID: "project-shadow", SpecDigest: shadowTestDigest("3"), PolicyDigest: shadowTestDigest("2")}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	recordFakeReviewIdentities(t, st)
	asked := ProductionReviewInvocationID(runID, 1)
	other := ProductionReviewInvocationID(runID, 2)
	w := &productionPublicationWorkflow{
		store: st,
		reviewAdmitter: func(
			ctx context.Context, role domain.RoleName, runID domain.RunID, _ domain.InvocationID, at time.Time,
		) (domain.ReviewAdmission, error) {
			return fake.AdmitReview(ctx, role, runID, other, at)
		},
		now: func() time.Time { return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC) },
	}
	if _, err := w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, asked); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("admission resolved for another invocation = %v, want a refused mismatch", err)
	}
	for _, id := range []domain.InvocationID{asked, other} {
		if _, found, err := w.storedReviewAdmission(ctx, domain.RoleReviewer, runID, id); err != nil || found {
			t.Fatalf("stored admission for %s = %t, %v; want none", id, found, err)
		}
	}
}
