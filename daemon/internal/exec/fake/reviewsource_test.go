package fake_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

var fixedTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func reviewRequest(head string) exec.ReviewRequest {
	_, instructions, _ := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	return exec.ReviewRequest{
		RunID: "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: "base-sha", HeadSHA: head,
		Workspace: "/candidate", Verification: exec.ReviewVerificationEvidence{
			Outcome:                domain.VerificationPassed,
			RecipeDigest:           domain.Digest("sha256:" + strings.Repeat("c", 64)),
			EvidenceSnapshotDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		}, Instructions: instructions, RequestedAt: fixedTime,
		Admission: fake.ReviewAdmission(domain.RoleReviewer, "run-1", "review-run-1-1"),
	}
}

func pollUntilResult(t *testing.T, s *fake.ReviewSource, id domain.InvocationID) (exec.ReviewResult, int) {
	t.Helper()
	notReady := 0
	for range 32 {
		result, err := s.Poll(t.Context(), id)
		switch {
		case err == nil:
			return result, notReady
		case errors.Is(err, exec.ErrResultNotReady):
			notReady++
		default:
			t.Fatalf("poll %s: %v", id, err)
		}
	}
	t.Fatalf("poll %s: no result after 32 polls (broken script?)", id)
	return exec.ReviewResult{}, 0
}

func TestReviewSourceFindingsPass(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			HeadSHA: "cafebabe",
			Findings: []domain.Finding{{
				ID:        "finding-1",
				RunID:     "run-1",
				Source:    "codex",
				Severity:  "P2",
				Location:  &domain.FindingLocation{Path: "daemon/internal/exec/driver.go", StartLine: 12, EndLine: 12},
				Message:   "possible off-by-one",
				CreatedAt: fixedTime,
			}},
		},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("cafebabe")); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusCompleted {
		t.Errorf("inspect = %v, %v; want completed", status, err)
	}
	result, notReady := pollUntilResult(t, s, "inv-1")
	if notReady != 0 {
		t.Errorf("not-ready polls = %d, want 0", notReady)
	}
	if result.InvocationID != "inv-1" {
		t.Errorf("result invocation_id = %q, want stamped %q", result.InvocationID, "inv-1")
	}
	if len(result.Findings) != 1 {
		t.Fatalf("findings = %d, want 1", len(result.Findings))
	}
	if err := result.Validate(); err != nil {
		t.Errorf("committed result must validate: %v", err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "cafebabe"); err != nil {
		t.Errorf("verify against the reviewed head = %v, want nil", err)
	}
}

func TestReviewSourceCleanPass(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result:  exec.ReviewResult{HeadSHA: "cafebabe"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("cafebabe")); err != nil {
		t.Fatal(err)
	}
	result, _ := pollUntilResult(t, s, "inv-1")
	if len(result.Findings) != 0 {
		t.Errorf("clean pass findings = %d, want 0", len(result.Findings))
	}
	if err := result.Validate(); err != nil {
		t.Errorf("clean-pass result must validate: %v", err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "cafebabe"); err != nil {
		t.Errorf("verify = %v, want nil", err)
	}
}

func TestReviewSourceStaleHeadFailsVerify(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result:  exec.ReviewResult{HeadSHA: "0ld0ld"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("0ld0ld")); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "0ld0ld"); !errors.Is(err, exec.ErrResultNotReady) {
		t.Errorf("verify before result = %v, want ErrResultNotReady", err)
	}
	pollUntilResult(t, s, "inv-1")

	if err := s.Verify(t.Context(), "inv-1", "base-sha", "n3wn3w"); !errors.Is(err, exec.ErrStaleHead) {
		t.Errorf("verify against a newer head = %v, want ErrStaleHead", err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "0ld0ld"); err != nil {
		t.Errorf("verify against the reviewed head = %v, want nil", err)
	}
}

func TestReviewSourceResultHeadMismatchFailsVerify(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result:  exec.ReviewResult{HeadSHA: "headB"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("headA")); err != nil {
		t.Fatal(err)
	}
	result, _ := pollUntilResult(t, s, "inv-1")
	if result.HeadSHA != "headB" {
		t.Errorf("polled result head = %q, want the committed %q", result.HeadSHA, "headB")
	}

	if err := s.Verify(t.Context(), "inv-1", "base-sha", "headB"); !errors.Is(err, fake.ErrResultHeadMismatch) {
		t.Errorf("verify against the result head = %v, want ErrResultHeadMismatch", err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "headA"); !errors.Is(err, fake.ErrResultHeadMismatch) {
		t.Errorf("verify against the requested head = %v, want ErrResultHeadMismatch", err)
	}
}

func TestReviewSourceDelayedReview(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome:         fake.OutcomeComplete,
		PendingInspects: 1,
		PendingPolls:    2,
		Result:          exec.ReviewResult{HeadSHA: "cafebabe"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("cafebabe")); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusRunning {
		t.Errorf("first inspect = %v, %v; want running", status, err)
	}
	if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusCompleted {
		t.Errorf("second inspect = %v, %v; want completed", status, err)
	}
	result, notReady := pollUntilResult(t, s, "inv-1")
	if notReady != 2 {
		t.Errorf("not-ready polls = %d, want the scripted 2", notReady)
	}
	if result.HeadSHA != "cafebabe" {
		t.Errorf("result head = %q", result.HeadSHA)
	}
}

func TestReviewSourceFailedWaitsForExecution(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		PendingInspects: 2,
		Outcome:         fake.OutcomeFail,
		Result:          exec.ReviewResult{HeadSHA: "cafebabe"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("cafebabe")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Poll(t.Context(), "inv-1"); !errors.Is(err, exec.ErrResultNotReady) {
		t.Errorf("poll while still running = %v, want ErrResultNotReady", err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "cafebabe"); !errors.Is(err, exec.ErrResultNotReady) {
		t.Errorf("verify while still running = %v, want ErrResultNotReady", err)
	}

	for range 2 {
		if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusRunning {
			t.Fatalf("inspect during lag = %v, %v; want running", status, err)
		}
	}
	if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusFailed {
		t.Fatalf("inspect after lag = %v, %v; want failed", status, err)
	}
	if _, err := s.Poll(t.Context(), "inv-1"); !errors.Is(err, exec.ErrNoResult) {
		t.Errorf("poll after failure = %v, want ErrNoResult", err)
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "cafebabe"); !errors.Is(err, exec.ErrNoResult) {
		t.Errorf("verify after failure = %v, want ErrNoResult", err)
	}
}

func TestReviewSourceCrashBeforeResult(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome: fake.OutcomeCrashBeforeResult,
		Result:  exec.ReviewResult{HeadSHA: "cafebabe"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("cafebabe")); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusGone {
		t.Errorf("inspect = %v, %v; want gone", status, err)
	}
	if _, err := s.Poll(t.Context(), "inv-1"); !errors.Is(err, exec.ErrNoResult) {
		t.Errorf("poll after crash-before-result = %v, want ErrNoResult", err)
	}
}

func TestReviewSourceCrashAfterResultRecoverable(t *testing.T) {
	s := fake.NewReviewSource()
	s.Script("inv-1", fake.ReviewScript{
		Outcome: fake.OutcomeCrashAfterResult,
		Result:  exec.ReviewResult{HeadSHA: "cafebabe"},
	})

	if err := s.RequestReview(t.Context(), "inv-1", reviewRequest("cafebabe")); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Inspect(t.Context(), "inv-1"); err != nil || status != exec.StatusGone {
		t.Errorf("inspect = %v, %v; want gone", status, err)
	}
	first, err := s.Poll(t.Context(), "inv-1")
	if err != nil {
		t.Fatalf("result must be recoverable by id: %v", err)
	}
	if first.InvocationID != "inv-1" || first.HeadSHA != "cafebabe" {
		t.Errorf("recovered result = %+v; want inv-1, cafebabe", first)
	}
	acc := newAcceptor()
	acc.accept(t, "inv-1", first)
	second, err := s.Poll(t.Context(), "inv-1")
	if err != nil {
		t.Fatal(err)
	}
	if acc.accept(t, "inv-1", second) {
		t.Error("second poll accepted as a new result; want identical replay")
	}
	if err := s.Verify(t.Context(), "inv-1", "base-sha", "cafebabe"); err != nil {
		t.Errorf("verify the recovered result = %v, want nil", err)
	}
}

func TestReviewSourceGuards(t *testing.T) {
	s := fake.NewReviewSource()
	if err := s.RequestReview(t.Context(), "inv-unscripted", reviewRequest("cafebabe")); !errors.Is(err, fake.ErrUnscripted) {
		t.Errorf("unscripted request = %v, want ErrUnscripted", err)
	}
}
