package reviewstore_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/reviewstore"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var reviewEpoch = time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

func testReviewRequest(t *testing.T) exec.ReviewRequest {
	t.Helper()
	_, instructions, err := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return exec.ReviewRequest{
		Admission: fake.ReviewAdmission(domain.RoleReviewer, "run-1", "review-fixture"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Workspace: "/seed/candidate", Verification: exec.ReviewVerificationEvidence{
			Outcome:                domain.VerificationPassed,
			RecipeDigest:           domain.Digest("sha256:" + strings.Repeat("c", 64)),
			EvidenceSnapshotDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		}, Instructions: instructions, RequestedAt: reviewEpoch,
	}
}

func TestCodexReviewJournalRoundTripsRequestAndOutcome(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	journal := reviewstore.New(storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{}))
	const id = "review-run-1"
	request := testReviewRequest(t)
	if err := journal.PutCodexReviewRequest(ctx, id, request); err != nil {
		t.Fatal(err)
	}
	if got, err := journal.GetCodexReviewRequest(ctx, id); err != nil || !reflect.DeepEqual(got, request) {
		t.Fatalf("stored request = %#v, %v", got, err)
	}
	result := exec.ReviewResult{
		InvocationID: id, BaseSHA: request.BaseSHA, HeadSHA: request.HeadSHA,
		Admission:           request.Admission,
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   request.Instructions.ResultDigest,
		CompletedAt:         reviewEpoch,
	}
	collectionEvidence := domain.Digest("sha256:" + strings.Repeat("c", 64))
	evidence, err := reviewjournal.CodexReviewResultEvidence(result, collectionEvidence)
	if err != nil {
		t.Fatal(err)
	}
	result.CompletionEvidence = evidence
	outcome := reviewjournal.CodexReviewSourceOutcome{
		InvocationID: id, Result: &result, CollectionEvidence: collectionEvidence,
		Collection: &reviewjournal.CodexReviewRetainedCollection{Result: []byte("{}"), Events: []byte("ev\n")},
	}
	if err := journal.PutCodexReviewOutcome(ctx, id, outcome); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := journal.GetCodexReviewOutcome(ctx, id); err != nil || ready {
		t.Fatalf("collected outcome = ready %v, %v", ready, err)
	}
	if err := journal.MarkCodexReviewOutcomeReady(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := journal.PutCodexReviewOutcome(ctx, id, outcome); err != nil {
		t.Fatalf("replay outcome after ready transition: %v", err)
	}
	if got, ready, err := journal.GetCodexReviewOutcome(ctx, id); err != nil || !ready || !reflect.DeepEqual(got, outcome) {
		t.Fatalf("ready outcome = %#v, ready %v, %v", got, ready, err)
	}
}

func TestDecodeCodexReviewRejectsUnknownAndTrailingFields(t *testing.T) {
	t.Parallel()
	for _, body := range [][]byte{
		[]byte(`{"run_id":"run-1","unknown":true}`),
		[]byte(`{"run_id":"run-1"} {"run_id":"run-2"}`),
	} {
		_, err := reviewstore.DecodeRecord[struct {
			RunID string `json:"run_id"`
		}](body)
		if err == nil {
			t.Fatalf("reviewstore.DecodeRecord(%q) succeeded", body)
		}
	}
}

func TestCodexReviewJournalClassifiesRejectedPersistedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, path, store.Options{})
	journal := reviewstore.New(st)
	request := testReviewRequest(t)
	if err := journal.PutCodexReviewRequest(ctx, "review-run-1", request); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, body := range []string{`{"run_id":"run-1"}`, `{"run_id":`} {
		if _, err := db.ExecContext(ctx,
			`UPDATE codex_review_requests SET body = ? WHERE invocation_id = ?`,
			body, "review-run-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := journal.GetCodexReviewRequest(ctx, "review-run-1"); !errors.Is(err, reviewjournal.ErrCodexReviewRequestRejected) {
			t.Fatalf("invalid persisted request %q = %v, want ErrCodexReviewRequestRejected", body, err)
		}
	}
	requestBody, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func(map[string]json.RawMessage){
		"no instructions": func(fields map[string]json.RawMessage) { delete(fields, "instructions") },
		"no admission":    func(fields map[string]json.RawMessage) { delete(fields, "admission") },
		"an invalid admission": func(fields map[string]json.RawMessage) {
			fields["admission"] = json.RawMessage(`{"invocation_id":"review-run-1"}`)
		},
		"an evaluated commit": func(fields map[string]json.RawMessage) {
			fields["evaluated_sha"] = json.RawMessage(`"` + strings.Repeat("e", 40) + `"`)
		},
	} {
		fields := make(map[string]json.RawMessage)
		if err := json.Unmarshal(requestBody, &fields); err != nil {
			t.Fatal(err)
		}
		damage(fields)
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx,
			`UPDATE codex_review_requests SET body = ?, body_digest = ? WHERE invocation_id = ?`,
			string(body), fmt.Sprintf("sha256:%x", sha256.Sum256(body)), "review-run-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := journal.GetCodexReviewRequest(ctx, "review-run-1"); !errors.Is(err, reviewjournal.ErrCodexReviewRequestRejected) {
			t.Fatalf("persisted request with %s = %v, want ErrCodexReviewRequestRejected", name, err)
		}
	}
	outcome := reviewjournal.CodexReviewSourceOutcome{
		InvocationID: "review-run-1", FailureClass: domain.ReviewFailureContradiction,
		Failure: "invalid reviewer result",
	}
	if err := journal.PutCodexReviewOutcome(ctx, "review-run-1", outcome); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"invocation_id":"review-run-1"}`, `{"invocation_id":`} {
		if _, err := db.ExecContext(ctx,
			`UPDATE codex_review_outcomes SET body = ? WHERE invocation_id = ?`,
			body, "review-run-1"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := journal.GetCodexReviewOutcome(ctx, "review-run-1"); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected) {
			t.Fatalf("invalid persisted outcome %q = %v, want ErrCodexReviewOutcomeRejected", body, err)
		}
	}
}

func TestCodexReviewJournalRejectsRewrittenOutcomeAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, path, store.Options{})
	journal := reviewstore.New(st)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, ready := range []bool{false, true} {
		id := "review-outcome-collected"
		if ready {
			id = "review-outcome-ready"
		}
		request := testReviewRequest(t)
		if err := journal.PutCodexReviewRequest(ctx, id, request); err != nil {
			t.Fatal(err)
		}
		collectionEvidence := domain.Digest("sha256:" + strings.Repeat("e", 64))
		result := exec.ReviewResult{
			InvocationID: domain.InvocationID(id), BaseSHA: request.BaseSHA, HeadSHA: request.HeadSHA,
			Admission:           request.Admission,
			ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("f", 64)),
			InstructionDigest:   request.Instructions.ResultDigest,
			CompletedAt:         reviewEpoch,
			Findings: []domain.Finding{{
				ID: "finding-1", RunID: request.RunID, Source: "codex_local", Severity: "P1",
				Location: &domain.FindingLocation{Path: "main.go", StartLine: 1, EndLine: 1}, Message: "unsafe", RawText: "unsafe", CreatedAt: reviewEpoch,
			}},
		}
		result.CompletionEvidence, err = reviewjournal.CodexReviewResultEvidence(result, collectionEvidence)
		if err != nil {
			t.Fatal(err)
		}
		outcome := reviewjournal.CodexReviewSourceOutcome{
			InvocationID: domain.InvocationID(id), Result: &result, CollectionEvidence: collectionEvidence,
			Collection: &reviewjournal.CodexReviewRetainedCollection{Result: []byte("{}"), Events: []byte("ev\n")},
		}
		if err := journal.PutCodexReviewOutcome(ctx, id, outcome); err != nil {
			t.Fatal(err)
		}
		if !ready {
			if _, err := db.ExecContext(ctx,
				`UPDATE codex_review_outcomes SET state = 'ready' WHERE invocation_id = ?`, id); err != nil {
				t.Fatal(err)
			}
			if _, _, err := journal.GetCodexReviewOutcome(ctx, id); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected) {
				t.Fatalf("rewritten outcome state = %v, want ErrCodexReviewOutcomeRejected", err)
			}
			if err := journal.MarkCodexReviewOutcomeReady(ctx, id); !errors.Is(err, runnerio.ErrConformance) {
				t.Fatalf("ready transition with rewritten state = %v, want ErrConformance", err)
			}
			if _, err := db.ExecContext(ctx,
				`UPDATE codex_review_outcomes SET state = 'collected' WHERE invocation_id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}
		if ready {
			if err := journal.MarkCodexReviewOutcomeReady(ctx, id); err != nil {
				t.Fatal(err)
			}
			if _, gotReady, err := journal.GetCodexReviewOutcome(ctx, id); err != nil || !gotReady {
				t.Fatalf("authenticated ready outcome = %v, %v", gotReady, err)
			}
		}
		result.Findings = nil
		result.CompletionEvidence, err = reviewjournal.CodexReviewResultEvidence(result, collectionEvidence)
		if err != nil {
			t.Fatal(err)
		}
		body, err := reviewstore.MarshalRecord(reviewjournal.CodexReviewSourceOutcome{
			InvocationID: domain.InvocationID(id), Result: &result, CollectionEvidence: collectionEvidence,
			Collection: &reviewjournal.CodexReviewRetainedCollection{Result: []byte("{}"), Events: []byte("ev\n")},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx,
			`UPDATE codex_review_outcomes SET body = ? WHERE invocation_id = ?`, string(body), id); err != nil {
			t.Fatal(err)
		}
		if _, _, err := journal.GetCodexReviewOutcome(ctx, id); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeRejected) {
			t.Fatalf("rewritten outcome ready=%v = %v, want ErrCodexReviewOutcomeRejected", ready, err)
		}
	}
}

func TestPutCodexReviewOutcomeRefusesUnresolvableEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	journal := reviewstore.New(st)
	runID := "review-unresolvable-1"
	collectionEvidence := domain.Digest("sha256:" + strings.Repeat("c", 64))
	result := exec.ReviewResult{
		InvocationID: domain.InvocationID(runID), BaseSHA: strings.Repeat("a", 40),
		HeadSHA:             strings.Repeat("b", 40),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		CompletedAt:         reviewEpoch,
	}
	evidence, err := reviewjournal.CodexReviewResultEvidence(result, collectionEvidence)
	if err != nil {
		t.Fatal(err)
	}
	result.CompletionEvidence = evidence
	outcome := reviewjournal.CodexReviewSourceOutcome{
		InvocationID: domain.InvocationID(runID), Result: &result, CollectionEvidence: collectionEvidence,
	}
	if err := journal.PutCodexReviewOutcome(ctx, runID, outcome); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Fatalf("put outcome without retained collection = %v, want ErrInvalidReviewCompletionEvidence", err)
	}
	if _, _, err := journal.GetCodexReviewOutcome(ctx, runID); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
		t.Fatalf("refused outcome reached the store: %v", err)
	}
}

func TestPutCodexReviewRequestRefusesAnIncompleteRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	journal := reviewstore.New(storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{}))
	for id, tc := range map[string]struct {
		change func(*exec.ReviewRequest)
		want   error
	}{
		"review-unbound-1": {func(r *exec.ReviewRequest) { r.HeadSHA = "" }, domain.ErrEmptyField},
		"review-untimed-1": {func(r *exec.ReviewRequest) { r.RequestedAt = time.Time{} }, domain.ErrMissingTimestamp},
		"review-zoned-1": {
			func(r *exec.ReviewRequest) { r.RequestedAt = reviewEpoch.In(time.FixedZone("operator", 3600)) },
			domain.ErrTimestampNotUTC,
		},
	} {
		request := testReviewRequest(t)
		tc.change(&request)
		if err := journal.PutCodexReviewRequest(ctx, id, request); !errors.Is(err, tc.want) {
			t.Errorf("put %s = %v, want %v", id, err, tc.want)
		}
		if _, err := journal.GetCodexReviewRequest(ctx, id); !errors.Is(err, exec.ErrUnknownInvocation) {
			t.Errorf("refused request %s reached the store: %v", id, err)
		}
	}
}

func TestReviewJournalFormatGolden(t *testing.T) {
	t.Parallel()
	if reviewstore.JournalFormatName != "freeside.review.journal" ||
		reviewstore.JournalFormatWrite != 1 ||
		reviewstore.JournalFormatReadMin != 1 ||
		reviewstore.JournalFormatReadMax != 1 {
		t.Fatalf("unexpected journal format constants: %q write=%d read=[%d,%d]",
			reviewstore.JournalFormatName, reviewstore.JournalFormatWrite,
			reviewstore.JournalFormatReadMin, reviewstore.JournalFormatReadMax)
	}

	request := testReviewRequest(t)
	request.Admission.RunnerClass = domain.BackendCordonedHostProcess
	request.Admission.ExecutionHostID = domain.DaemonHostID
	if err := request.Validate(); err != nil {
		t.Fatalf("validate fixture request: %v", err)
	}
	reqBytes, err := json.MarshalIndent(request, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	reqBytes = append(reqBytes, '\n')
	golden.Assert(t, "review-request-v1", reqBytes)
	decodedReq, err := reviewstore.DecodeRecord[exec.ReviewRequest](reqBytes)
	if err != nil || !reflect.DeepEqual(decodedReq, request) {
		t.Fatalf("decode golden request = %#v, %v", decodedReq, err)
	}

	collectionEvidence := domain.Digest("sha256:" + strings.Repeat("e", 64))
	result := exec.ReviewResult{
		InvocationID:        "review-fixture",
		BaseSHA:             request.BaseSHA,
		HeadSHA:             request.HeadSHA,
		Admission:           request.Admission,
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("f", 64)),
		InstructionDigest:   request.Instructions.ResultDigest,
		CompletedAt:         reviewEpoch,
		Findings: []domain.Finding{{
			ID: "finding-1", RunID: request.RunID, Source: "codex_local", Severity: "P1",
			Location: &domain.FindingLocation{Path: "main.go", StartLine: 1, EndLine: 2},
			Message:  "check bounds", RawText: "check bounds", CreatedAt: reviewEpoch,
		}},
	}
	result.CompletionEvidence, err = reviewjournal.CodexReviewResultEvidence(result, collectionEvidence)
	if err != nil {
		t.Fatal(err)
	}
	outcome := reviewjournal.CodexReviewSourceOutcome{
		InvocationID:       "review-fixture",
		Result:             &result,
		CollectionEvidence: collectionEvidence,
		Collection:         &reviewjournal.CodexReviewRetainedCollection{Result: []byte(`{"findings":[]}`), Events: []byte("ev\n")},
	}
	if err := outcome.Validate(); err != nil {
		t.Fatalf("validate fixture outcome: %v", err)
	}
	outBytes, err := json.MarshalIndent(outcome, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	outBytes = append(outBytes, '\n')
	golden.Assert(t, "review-outcome-v1", outBytes)
	decodedOut, err := reviewstore.DecodeRecord[reviewjournal.CodexReviewSourceOutcome](outBytes)
	if err != nil || !reflect.DeepEqual(decodedOut, outcome) {
		t.Fatalf("decode golden outcome = %#v, %v", decodedOut, err)
	}
}
