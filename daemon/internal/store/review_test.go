package store_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestReviewRecordRoundTripsWithRawFindingsAndIsExclusiveWithFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	run := domain.Run{ID: "run-1", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	finding := domain.Finding{
		ID: "finding-1", RunID: run.ID, Source: "codex_local", Severity: "P2",
		Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 12, EndLine: 12}, Message: "unchecked error", RawText: "unchecked error",
		CreatedAt: when,
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-run-1-1", RunID: run.ID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-run-1-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)), Outcome: domain.ReviewFindings,
		FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutReviewRecord(ctx, record, []domain.Finding{finding})
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.LatestReviewRecord(ctx, run.ID)
		if err != nil {
			return err
		}
		if got.InvocationID != record.InvocationID || len(got.FindingIDs) != 1 {
			t.Fatalf("review record = %#v", got)
		}
		history, err := tx.ListReviewRecords(ctx, run.ID)
		if err != nil {
			return err
		}
		if len(history) != 1 || history[0].InvocationID != record.InvocationID {
			t.Fatalf("review history = %#v", history)
		}
		gotFinding, err := tx.GetFinding(ctx, finding.ID)
		if err != nil || !reflect.DeepEqual(gotFinding, finding) {
			t.Fatalf("finding = %#v, %v", gotFinding, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failure := domain.ReviewFailure{
		InvocationID: record.InvocationID, RunID: run.ID, Round: 1,
		BaseSHA: "base", HeadSHA: "head", Class: domain.ReviewFailureTransient,
		Reason: "lost session", ObservedAt: when,
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewFailure(ctx, failure)
	}); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("failure after result = %v", err)
	}
	failure.InvocationID = "review-run-1-alias"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewFailure(ctx, failure)
	}); err == nil {
		t.Fatal("same-round failure under a different invocation id succeeded")
	}
	failure.InvocationID = "review-run-1-2"
	failure.Round = 2
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewFailure(ctx, failure)
	}); err != nil {
		t.Fatal(err)
	}
	second, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-run-1-2-alias", RunID: run.ID, Round: 2,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-run-1-2-alias"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewRecord(ctx, second, nil)
	}); err == nil {
		t.Fatal("same-round result under a different invocation id succeeded")
	}
}

func TestReviewRetryUpsertsAndClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	run := domain.Run{ID: "run-retry", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	first := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	retry := domain.ReviewRetry{
		RunID: run.ID, InvocationID: "review-run-retry-1", Round: 1,
		BaseSHA: "base", HeadSHA: "head", ObservedAt: first, Reason: "transient poll failure",
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutReviewRetry(ctx, retry)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetReviewRetry(ctx, run.ID)
		if err != nil {
			return err
		}
		if got != retry {
			t.Fatalf("review retry = %#v, want %#v", got, retry)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	advanced := retry
	advanced.ObservedAt = first.Add(time.Second)
	advanced.Reason = "second transient poll failure"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewRetry(ctx, advanced)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetReviewRetry(ctx, run.ID)
		if err != nil {
			return err
		}
		if !got.ObservedAt.Equal(advanced.ObservedAt) || got.Reason != advanced.Reason {
			t.Fatalf("advanced review retry = %#v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			return tx.DeleteReviewRetry(ctx, run.ID)
		}); err != nil {
			t.Fatalf("delete review retry #%d: %v", i, err)
		}
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetReviewRetry(ctx, run.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("get after delete = %v", err)
	}
}

func TestReviewRecordCanonicalizesFindingOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	run := domain.Run{ID: "run-order", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	findings := []domain.Finding{
		{ID: "finding-z", RunID: run.ID, Source: "codex_local", Severity: "P2", Location: &domain.FindingLocation{Path: "z.go", StartLine: 1, EndLine: 1}, Message: "z", RawText: "z", CreatedAt: when},
		{ID: "finding-a", RunID: run.ID, Source: "codex_local", Severity: "P1", Location: &domain.FindingLocation{Path: "a.go", StartLine: 1, EndLine: 1}, Message: "a", RawText: "a", CreatedAt: when},
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-run-order-1", RunID: run.ID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-run-order-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)), Outcome: domain.ReviewFindings,
		FindingIDs: []domain.FindingID{findings[0].ID, findings[1].ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutReviewRecord(ctx, record, findings)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPutReviewRecordRejectsNonUTCCompletedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	run := domain.Run{ID: "run-1", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	finding := domain.Finding{
		ID: "finding-1", RunID: run.ID, Source: "codex_local", Severity: "P2",
		Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 12, EndLine: 12}, Message: "unchecked error", RawText: "unchecked error",
		CreatedAt: when,
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-run-1-1", RunID: run.ID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-run-1-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)), Outcome: domain.ReviewFindings,
		FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	record.CompletedAt = when.In(time.FixedZone("CEST", 2*60*60))

	err = st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewRecord(ctx, record, []domain.Finding{finding})
	})
	if !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("PutReviewRecord with a non-UTC completed_at = %v, want ErrTimestampNotUTC", err)
	}

	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.LatestReviewRecord(ctx, run.ID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("LatestReviewRecord after a refused write = %v, want ErrNotFound", err)
	}
}
