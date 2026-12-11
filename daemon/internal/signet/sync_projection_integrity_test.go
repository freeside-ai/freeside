package signet_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (f corpusFixture) seedTerminalRun(
	t *testing.T, runID domain.RunID, invocation domain.InvocationID,
	terminal, observed domain.ObservedInvocationStatus,
) {
	t.Helper()
	ctx := context.Background()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, invocation)))
	})
	admission := f.seedAdmission(t, runID, corpusStageID(runID), corpusAttempt(runID, invocation).ID, invocation)
	f.seedExport(t, admission)
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestoneTerminalRecorded, InvocationID: &invocation,
		Terminal: ptr(terminal), RecordedAt: f.at.Add(2 * time.Hour),
	})
	live := observed == domain.ObservedStatusRunning
	f.observe(t, domain.InvocationObservation{
		InvocationID: invocation, RunID: runID, Status: observed,
		Live: live, ObservedAt: f.at.Add(2 * time.Hour),
	})
}

func (f corpusFixture) seedObservationBindingFailureRun(t *testing.T, runID domain.RunID) {
	t.Helper()
	ctx := context.Background()
	owned := domain.InvocationID("inv-owned-" + string(runID))
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, owned)))
	})
	f.observe(t, domain.InvocationObservation{
		InvocationID: domain.InvocationID("inv-stranger-" + string(runID)), RunID: runID,
		Status: domain.ObservedStatusRunning, Live: false, ObservedAt: f.at,
	})
}

func TestHTTPBootstrapExcludesDamagedRunReturns200(t *testing.T) {
	t.Parallel()
	f := newCorpusFixture(t)
	f.seedAuthIdentity(t)
	f.seedTerminalRun(t, "run-healthy", "inv-healthy", domain.ObservedStatusCompleted, domain.ObservedStatusCompleted)
	f.seedObservationBindingFailureRun(t, "run-damaged")

	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := authenticatedRequest(t, handler, http.MethodGet, "/sync/bootstrap", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("bootstrap status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var bootstrap signet.BootstrapSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &bootstrap); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	if len(bootstrap.Runs) != 1 || bootstrap.Runs[0].Run.ID != "run-healthy" {
		t.Fatalf("bootstrap runs = %+v, want only run-healthy", bootstrap.Runs)
	}
}

func TestContentDigestOmittedWhenTimelineIntegrityFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("run timeline integrity failure", func(t *testing.T) {
		t.Parallel()
		f := newCorpusFixture(t)
		f.seedAuthIdentity(t)
		runID := domain.RunID("run-bad-timeline")
		invID := domain.InvocationID("inv-bad-timeline")
		seedDigestEntity(t, f, 401, runID, invID)
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.PutReviewRequest(ctx, domain.ReviewRequestRecord{
				InvocationID: "review-bad-1", RunID: runID, Round: 1,
				BaseSHA: corpusBaseSHA, HeadSHA: "cafebabe", RequestedAt: f.at.Add(time.Minute),
			})
		})
		db, err := sql.Open("sqlite", f.path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.ExecContext(ctx,
			`UPDATE review_requests SET body = json_set(body, '$.run_id', 'other-run') WHERE invocation_id = ?`,
			"review-bad-1",
		); err != nil {
			t.Fatal(err)
		}

		if _, err := f.service.GetRunTimeline(ctx, runID); !errors.Is(err, signet.ErrRunObservationIntegrity) {
			t.Fatalf("GetRunTimeline = %v, want ErrRunObservationIntegrity", err)
		}
		boot, err := f.service.Bootstrap(ctx)
		if err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}
		bootRun := runSnapshotByID(t, boot.Runs, runID)
		if bootRun.ContentDigest != nil {
			t.Errorf("Bootstrap run content_digest = %s, want nil", *bootRun.ContentDigest)
		}
		runs, err := f.service.ListRuns(ctx)
		if err != nil {
			t.Fatalf("ListRuns: %v", err)
		}
		if got := runSnapshotByID(t, runs, runID).ContentDigest; got != nil {
			t.Errorf("ListRuns run content_digest = %s, want nil", *got)
		}
		got, err := f.service.GetRun(ctx, runID)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.ContentDigest != nil {
			t.Errorf("GetRun content_digest = %s, want nil", *got.ContentDigest)
		}
	})

	t.Run("run timeline not-found row verdict", func(t *testing.T) {
		t.Parallel()
		f := newCorpusFixture(t)
		f.seedAuthIdentity(t)
		runID := domain.RunID("run-missing-finding")
		invID := domain.InvocationID("inv-missing-finding")
		seedDigestEntity(t, f, 402, runID, invID)
		reviewInv := domain.InvocationID("review-missing-finding-1")
		finding := domain.Finding{
			ID: "finding-missing-1", RunID: runID, Source: "codex_local",
			Location: &domain.FindingLocation{Path: "daemon/a.go", StartLine: 1, EndLine: 1},
			Message:  "missing finding", RawText: "missing finding", CreatedAt: f.at.Add(time.Minute),
		}
		review, err := domain.NewReviewRecord(domain.ReviewRecord{
			InvocationID: reviewInv, RunID: runID, Round: 1,
			Admission:           fake.RecordAdmission(domain.RoleReviewer, runID, reviewInv),
			ConfigurationDigest: testDigest("c"), InstructionDigest: testDigest("d"),
			BaseSHA: corpusBaseSHA, HeadSHA: "cafebabe", CompletedAt: f.at.Add(2 * time.Minute),
			CompletionEvidence: testDigest("e"),
			Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		entry, err := domain.NewModelAdjudicationEntry(
			finding.ID, domain.GoalAdjacent, nil, domain.RouteDefer, domain.ConfidenceHigh,
			"adjacent", nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		adjudication, err := domain.NewFindingAdjudication(
			runID, 1, testDigest("f"), review.InstructionDigest, testDigest("9"),
			[]domain.FindingAdjudicationEntry{entry}, "", f.at.Add(3*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		f.mustWrite(t, func(tx *store.WriteTx) error {
			if err := tx.PutReviewRequest(ctx, domain.ReviewRequestRecord{
				InvocationID: reviewInv, RunID: runID, Round: 1,
				BaseSHA: corpusBaseSHA, HeadSHA: "cafebabe", RequestedAt: f.at.Add(time.Minute),
			}); err != nil {
				return err
			}
			if err := tx.PutReviewRecord(ctx, review, []domain.Finding{finding}); err != nil {
				return err
			}
			if err := tx.PutFindingAdjudication(ctx, adjudication); err != nil {
				return err
			}
			return tx.PutFindingDisposition(ctx, domain.ReviewDispositionRecord{
				FindingID: finding.ID, RunID: runID, Round: 1,
				Disposition: domain.ReviewDispositionDeferred, Reason: "deferred",
				AdjudicationDigest: adjudication.Digest, CreatedAt: f.at.Add(4 * time.Minute),
			})
		})
		db, err := sql.Open("sqlite", f.path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.ExecContext(ctx, `DELETE FROM findings WHERE id = ?`, string(finding.ID)); err != nil {
			t.Fatal(err)
		}

		_, err = f.service.GetRunTimeline(ctx, runID)
		if !errors.Is(err, signet.ErrRunObservationIntegrity) || !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetRunTimeline = %v, want ErrRunObservationIntegrity wrapping ErrNotFound", err)
		}
		handler := signet.NewHTTPHandler(f.service, testAuthorizer)
		response := authenticatedRequest(t, handler, http.MethodGet, "/runs/"+string(runID)+"/timeline", nil)
		if response.Code != http.StatusNotFound {
			t.Fatalf("GET /runs/%s/timeline status = %d body=%s, want 404", runID, response.Code, response.Body.String())
		}
		boot, err := f.service.Bootstrap(ctx)
		if err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}
		if got := runSnapshotByID(t, boot.Runs, runID).ContentDigest; got != nil {
			t.Errorf("Bootstrap run content_digest = %s, want nil", *got)
		}
		runs, err := f.service.ListRuns(ctx)
		if err != nil {
			t.Fatalf("ListRuns: %v", err)
		}
		if got := runSnapshotByID(t, runs, runID).ContentDigest; got != nil {
			t.Errorf("ListRuns run content_digest = %s, want nil", *got)
		}
		got, err := f.service.GetRun(ctx, runID)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.ContentDigest != nil {
			t.Errorf("GetRun content_digest = %s, want nil", *got.ContentDigest)
		}
	})

	t.Run("task timeline integrity failure", func(t *testing.T) {
		t.Parallel()
		f := newCorpusFixture(t)
		f.seedAuthIdentity(t)
		runID := domain.RunID("run-bad-task-timeline")
		policy := f.seedPublishedRun(t, runID, "inv-bad-task-timeline")
		f.seedCompletionRecordsForPR(t, runID, policy, corpusReadyPRNumber+1)
		var taskID domain.TaskID
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			run, err := tx.GetRun(ctx, runID)
			taskID = run.TaskID
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := f.service.GetTaskTimeline(ctx, taskID); !errors.Is(err, signet.ErrRunObservationIntegrity) {
			t.Fatalf("GetTaskTimeline = %v, want ErrRunObservationIntegrity", err)
		}
		boot, err := f.service.Bootstrap(ctx)
		if err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}
		bootTask := taskSnapshotByID(t, boot.Tasks, taskID)
		if bootTask.ContentDigest != nil {
			t.Errorf("Bootstrap task content_digest = %s, want nil", *bootTask.ContentDigest)
		}
		requireValidDigest(t, "Bootstrap run", runSnapshotByID(t, boot.Runs, runID).ContentDigest)
	})
}
