package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestReviewRequestPersistenceAndTamper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, corruption := range []string{"none", "round", "head", "body", "time"} {
		t.Run(corruption, func(t *testing.T) {
			st := openTemplateStoreAt(t, t.TempDir()+"/requests.db", Options{})
			run := domain.Run{ID: "run-1", ProjectID: "project", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
			r := domain.ReviewRequestRecord{InvocationID: "review-1", RunID: run.ID, Round: 1, BaseSHA: "base", HeadSHA: "head", RequestedAt: time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)}
			if err := st.Write(ctx, func(tx *WriteTx) error {
				if err := tx.PutRun(ctx, run); err != nil {
					return err
				}
				return tx.PutReviewRequest(ctx, r)
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutReviewRequest(ctx, r) }); err != nil {
				t.Fatal(err)
			}
			changed := r
			changed.RequestedAt = changed.RequestedAt.Add(time.Second)
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutReviewRequest(ctx, changed) }); !errors.Is(err, ErrImmutableConflict) {
				t.Fatalf("changed request: %v", err)
			}
			alias := r
			alias.InvocationID = "alias"
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutReviewRequest(ctx, alias) }); err == nil {
				t.Fatal("duplicate round accepted")
			}
			mutations := map[string]string{
				"round": "UPDATE review_requests SET round=2",
				"head":  "UPDATE review_requests SET head_sha='other'",
				"body":  "UPDATE review_requests SET body='{}'",
				"time":  "UPDATE review_requests SET requested_at='other'",
			}
			if query, ok := mutations[corruption]; ok {
				if _, err := st.db.ExecContext(ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				rows, err := tx.ListReviewRequests(ctx, run.ID)
				if corruption == "none" && err == nil && (len(rows) != 1 || rows[0] != r) {
					t.Fatalf("roundtrip: %#v", rows)
				}
				return err
			})
			if (err != nil) != (corruption != "none") {
				t.Fatalf("read: %v", err)
			}
		})
	}
}

func TestListReviewRequestsReadsOnlyItsRunsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openScopedReadStore(t)
	request := func(runID domain.RunID, id domain.InvocationID, round int) domain.ReviewRequestRecord {
		return domain.ReviewRequestRecord{
			InvocationID: id, RunID: runID, Round: round, BaseSHA: "base", HeadSHA: "head", RequestedAt: scopedReadAt,
		}
	}
	first := []domain.ReviewRequestRecord{
		request(scopedFirstRun, "request-z", 1), request(scopedFirstRun, "request-a", 2),
	}
	second := []domain.ReviewRequestRecord{request(scopedSecondRun, "request-m", 1)}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, request := range []domain.ReviewRequestRecord{first[1], second[0], first[0]} {
			if err := tx.PutReviewRequest(ctx, request); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireRunScopedList(t, st, (*ReadTx).ListReviewRequests, first, second, func() {
		if _, err := st.db.ExecContext(ctx, `INSERT INTO review_requests
			(invocation_id, run_id, round, base_sha, head_sha, requested_at, body_digest, body)
			VALUES ('request-unreadable', ?, 2, 'base', 'head', ?, ?, 'not json')`,
			scopedSecondRun, formatTime(scopedReadAt), reviewBodyDigest("not json")); err != nil {
			t.Fatal(err)
		}
	})
}
