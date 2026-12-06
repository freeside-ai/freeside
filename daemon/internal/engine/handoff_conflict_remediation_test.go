package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestOrdinaryRemediationInputKeepsItsBytes(t *testing.T) {
	t.Parallel()
	type legacyRemediationInput struct {
		Version              string                     `json:"version"`
		RunID                domain.RunID               `json:"run_id"`
		Round                int                        `json:"round"`
		BaseSHA              string                     `json:"base_sha"`
		HeadSHA              string                     `json:"head_sha"`
		Instruction          string                     `json:"instruction"`
		CandidatePatchBase64 []byte                     `json:"candidate_patch_base64"`
		Adjudication         domain.FindingAdjudication `json:"adjudication"`
		Findings             []domain.Finding           `json:"findings"`
		ExternalFindings     []quotedExternalFinding    `json:"external_findings,omitempty"`
		DriftAuditDigest     domain.Digest              `json:"drift_audit_digest,omitempty"`
		Reversals            []remediationReversal      `json:"reversals,omitempty"`
	}
	adjudication := domain.FindingAdjudication{
		RunID: "run-1", Round: 2, Revision: 1,
		Entries: []domain.FindingAdjudicationEntry{{FindingID: "finding-1"}},
	}
	findings := []domain.Finding{{ID: "finding-1", RunID: "run-1", Message: "a finding"}}
	legacy, err := json.Marshal(legacyRemediationInput{
		Version: remediationInputVersion, RunID: "run-1", Round: 2,
		BaseSHA: strings.Repeat("b", 40), HeadSHA: strings.Repeat("c", 40),
		Instruction: remediationInstruction, CandidatePatchBase64: []byte("patch"),
		Adjudication: adjudication, Findings: findings,
	})
	if err != nil {
		t.Fatal(err)
	}
	current, err := json.Marshal(remediationInput{
		Version: remediationInputVersion, RunID: "run-1", Round: 2,
		BaseSHA: strings.Repeat("b", 40), HeadSHA: strings.Repeat("c", 40),
		Instruction: remediationInstruction, CandidatePatchBase64: []byte("patch"),
		Adjudication: &adjudication, Findings: findings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(current, legacy) {
		t.Fatalf("ordinary input = %s, want %s", current, legacy)
	}
}

func handoffConflictAuthority(cause domain.HandoffConflictCause) domain.PublicationSuccessor {
	return domain.PublicationSuccessor{
		Version: domain.PublicationHandoffConflictVersion, Origin: domain.PublicationSuccessorHandoffConflict,
		RunID: "run-1", PredecessorItemID: "production-ready-run-1",
		PriorReviewInvocationID: "review-2", ReviewRound: 3,
		Reentry:              &domain.PublicationSuccessorReentry{BaseSHA: "tip-sha", HeadSHA: "head-sha"},
		HandoffConflictCause: cause, FirstPublication: true,
	}
}

func TestHandoffConflictInputValidFor(t *testing.T) {
	t.Parallel()
	textual := handoffConflictAuthority(domain.HandoffConflictTextual)
	failed := handoffConflictAuthority(domain.HandoffConflictMergeVerificationFailed)
	paths := handoffConflictInput{
		TipSHA: "tip-sha", Cause: domain.HandoffConflictTextual,
		ConflictedPaths: []string{`"a.go"`}, PathsTruncated: true,
	}
	verification := handoffConflictInput{
		TipSHA: "tip-sha", Cause: domain.HandoffConflictMergeVerificationFailed,
		ReportDigest:           domain.Digest("sha256:" + strings.Repeat("a", 64)),
		VerificationSteps:      []verify.Step{{Argv: []string{"make", "test"}, ExitCode: 2}},
		TranscriptDigest:       domain.Digest("sha256:" + strings.Repeat("b", 64)),
		VerificationTranscript: "FAIL", TranscriptTruncated: true,
	}
	if !paths.validFor(textual) || !verification.validFor(failed) {
		t.Fatal("a handoff conflict's own account was refused")
	}
	if paths.validFor(failed) || verification.validFor(textual) {
		t.Fatal("an account was admitted under the other cause")
	}
	for name, input := range map[string]handoffConflictInput{
		"other tip": func() handoffConflictInput { i := paths; i.TipSHA = "evidence-base"; return i }(),
		"a report":  func() handoffConflictInput { i := paths; i.ReportDigest = verification.ReportDigest; return i }(),
		"a transcript": func() handoffConflictInput {
			i := paths
			i.VerificationTranscript = "output"
			return i
		}(),
		"too many paths": func() handoffConflictInput {
			i := paths
			i.ConflictedPaths = make([]string, handoffConflictPathLimit+1)
			return i
		}(),
	} {
		if input.validFor(textual) {
			t.Errorf("%s: textual account admitted", name)
		}
	}
	for name, input := range map[string]handoffConflictInput{
		"a path": func() handoffConflictInput {
			i := verification
			i.ConflictedPaths = []string{`"a.go"`}
			return i
		}(),
		"truncated paths": func() handoffConflictInput { i := verification; i.PathsTruncated = true; return i }(),
		"no report":       func() handoffConflictInput { i := verification; i.ReportDigest = ""; return i }(),
		"long transcript": func() handoffConflictInput {
			i := verification
			i.VerificationTranscript = strings.Repeat("x", handoffConflictTranscriptBytes+1)
			return i
		}(),
	} {
		if input.validFor(failed) {
			t.Errorf("%s: verification account admitted", name)
		}
	}
	unsealed := textual
	unsealed.Reentry = nil
	if paths.validFor(unsealed) {
		t.Fatal("an account was admitted without a sealed tip")
	}
}

func TestHandoffConflictOnAnUnboundCheckBlocks(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{}
	task := productionPublicationTask{RunID: "run-1", PublicationID: "publish-run-1", HeadSHA: "head-1"}
	check := domain.HandoffCheck{
		RunID: task.RunID, PublicationID: task.PublicationID, HeadSHA: task.HeadSHA,
		EvidenceBaseSHA: "base-1", TipSHA: "base-2",
	}
	for _, cause := range domain.AllHandoffConflictCauses {
		_, _, ok, err := w.handoffConflictSuccessor(t.Context(), task, check, cause)
		if ok || err != nil {
			t.Fatalf("%s: remediates = %v, err = %v; want a block", cause, ok, err)
		}
	}
}

func TestHandoffStopsOnAMissingHostExecutorAndANoImageHistoryRecipe(t *testing.T) {
	t.Parallel()
	task := productionPublicationTask{RunID: "run-1", PublicationID: "publish-run-1", HeadSHA: strings.Repeat("c", 40)}
	tip, merge := strings.Repeat("e", 40), strings.Repeat("f", 40)
	for _, stop := range []struct {
		name      string
		err       error
		firstLine string
	}{
		{
			"host executor", fmt.Errorf("verify: %w", &hostVerificationUnavailable{refusal: errors.New("no executor")}),
			"Host verification refused: ",
		},
		{
			"history without an image", fmt.Errorf("verify: %w", &selfCheckHistoryRefused{argv0: "make"}),
			"History refused: ",
		},
	} {
		account, stopped := handoffStopAccount(task, tip, merge, "", stop.err)
		first, _, _ := strings.Cut(account, "\n")
		if !stopped || !strings.HasPrefix(first, stop.firstLine) ||
			!strings.Contains(account, task.HeadSHA) || !strings.Contains(account, tip) || !strings.Contains(account, merge) {
			t.Errorf("%s: stop = %t, account = %q", stop.name, stopped, account)
		}
	}
}

func TestHandoffConflictBlocksForATrustReevaluationAContinuationOrAForeignHead(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{
		store: storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{}),
	}
	check := domain.HandoffCheck{
		RunID: "run-1", PublicationID: "publish-run-1", HeadSHA: "head-1",
		EvidenceBaseSHA: "base-1", TipSHA: "base-2", WorkflowAuditID: 1,
	}
	plain := productionPublicationTask{RunID: "run-1", PublicationID: "publish-run-1", HeadSHA: "head-1"}
	reevaluation, continuation, foreign := plain, plain, plain
	reevaluation.reevaluation = &productionReevaluation{}
	continuation.continuation = &domain.PublicationContinuationIntent{}
	foreign.Successor = &domain.PublicationSuccessor{
		Reentry: &domain.PublicationSuccessorReentry{Reason: domain.ReadinessInvalidationHeadChanged},
	}
	for name, task := range map[string]productionPublicationTask{
		"trust reevaluation": reevaluation, "continuation": continuation, "foreign head": foreign,
	} {
		_, _, ok, err := w.handoffConflictSuccessor(t.Context(), task, check, domain.HandoffConflictTextual)
		if ok || err != nil {
			t.Errorf("%s: remediates = %v, err = %v; want a block", name, ok, err)
		}
	}
}

func TestHandoffRemediationInputOverTheDeliveryCapIsUndeliverable(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{}
	task := productionPublicationTask{RunID: "run-1", PublicationID: "publish-run-1", HeadSHA: strings.Repeat("c", 40)}
	input := remediationInput{
		Version: remediationInputVersion, RunID: "run-1", Round: 1,
		BaseSHA: strings.Repeat("b", 40), HeadSHA: task.HeadSHA,
		CandidatePatchBase64: make([]byte, exec.ProductionMaxInputBytes),
	}
	_, err := w.prepareUnadjudicatedRemediation(task, domain.AgentInvocation{}, domain.ReviewRecord{},
		input, domain.PublicationSuccessor{}, "handoff")
	if !errors.Is(err, ErrRemediationInputUndeliverable) {
		t.Fatalf("over-cap input = %v, want ErrRemediationInputUndeliverable", err)
	}
}

func TestHandoffConflictAccountBoundsAndQuotesTheConflictedPaths(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{}
	long := strings.Repeat("p", handoffConflictPathBytes+10)
	paths := append([]string{long, "a\nb.go"}, make([]string, handoffConflictPathLimit)...)
	conflict := handoffConflict{cause: domain.HandoffConflictTextual, merge: &publish.MergeConflictError{Paths: paths}}
	account, err := w.handoffConflictAccount(domain.HandoffCheck{TipSHA: "tip-sha"}, conflict, "verify-handoff")
	if err != nil {
		t.Fatal(err)
	}
	if len(account.ConflictedPaths) != handoffConflictPathLimit || !account.PathsTruncated {
		t.Fatalf("account keeps %d paths, truncated %v; want %d and true",
			len(account.ConflictedPaths), account.PathsTruncated, handoffConflictPathLimit)
	}
	if account.ConflictedPaths[0] != strconv.Quote(long[:handoffConflictPathBytes]+"...") ||
		account.ConflictedPaths[1] != `"a\nb.go"` {
		t.Fatalf("conflicted paths = %q, want each cut and quoted", account.ConflictedPaths[:2])
	}
}

func TestHandoffStopRowNamingAnotherTaskHeadOrTipIsRefused(t *testing.T) {
	t.Parallel()
	task := productionPublicationTask{RunID: "run-1", PublicationID: "publish-run-1", HeadSHA: strings.Repeat("c", 40)}
	check := domain.HandoffCheck{TipSHA: strings.Repeat("e", 40)}
	body := []byte("handoff stop evidence\n")
	digest := domain.Digest(contentaddr.Sum(body))
	valid := productionHandoffStop{
		Version: productionHandoffStopVersion, TaskKey: task.intentKey(),
		HeadSHA: task.HeadSHA, TipSHA: check.TipSHA, MergeSHA: strings.Repeat("f", 40),
		Artifacts: []domain.Artifact{{ID: "handoff-stop-evidence", Digest: digest}},
	}
	otherTask, otherHead, otherTip := valid, valid, valid
	otherTask.TaskKey = "another-task"
	otherHead.HeadSHA = strings.Repeat("d", 40)
	otherTip.TipSHA = strings.Repeat("a", 40)
	for name, tc := range map[string]struct {
		stop productionHandoffStop
		want error
	}{
		"its own":      {valid, nil},
		"another task": {otherTask, domain.ErrParentKeyMismatch},
		"another head": {otherHead, domain.ErrParentKeyMismatch},
		"another tip":  {otherTip, domain.ErrParentKeyMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
			payload, err := json.Marshal(tc.stop)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, _, err := tx.RecordInbox(ctx, handoffStopKey(task), productionHandoffStopKind, payload)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			w := &productionPublicationWorkflow{store: st, artifacts: &findingAdjudicationArtifactStore{
				bodies: map[domain.Digest][]byte{digest: body},
			}}
			_, found, err := w.loadHandoffStop(ctx, task, check)
			if !errors.Is(err, tc.want) || (tc.want == nil) != found {
				t.Fatalf("loadHandoffStop = %v, %v; want %v", found, err, tc.want)
			}
		})
	}
}

func TestRemediationFirstRoundRefusesARoundWhoseStageExists(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	run := domain.Run{
		ID: "run-1", ProjectID: "proj-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{ID: remediationStageID("run-1", 2), RunID: "run-1", Name: productionStageName}},
	}
	intent := &preparedRemediationIntent{request: remediationInvocationRequest{RunID: "run-1", Round: 2}}
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return intent.commitFirstRound(ctx, tx)
	})
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("commit over an existing stage = %v, want ErrImmutableTransition", err)
	}
}

func TestHandoffConflictBlocksOnTheReasonAndEvidenceOfItsCause(t *testing.T) {
	t.Parallel()
	checkpoint := productionVerificationCheckpoint{Artifacts: []domain.Artifact{{ID: "candidate-evidence"}}}
	verification := []domain.Artifact{{ID: "merge-verification"}}
	textual := handoffConflict{cause: domain.HandoffConflictTextual, merge: &publish.MergeConflictError{}}
	failed := handoffConflict{cause: domain.HandoffConflictMergeVerificationFailed, verification: verification}
	if textual.blockReason() != productionBlockHandoffConflict ||
		textual.blockArtifacts(checkpoint)[0].ID != "candidate-evidence" {
		t.Errorf("textual conflict blocks on %q with %v", textual.blockReason(), textual.blockArtifacts(checkpoint))
	}
	if failed.blockReason() != productionBlockHandoffVerification ||
		failed.blockArtifacts(checkpoint)[0].ID != "merge-verification" {
		t.Errorf("failed merge verification blocks on %q with %v", failed.blockReason(), failed.blockArtifacts(checkpoint))
	}
}
