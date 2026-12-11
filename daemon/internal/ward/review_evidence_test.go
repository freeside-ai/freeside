package ward

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestDecodeRetainedCodexReviewPreservesInvalidUTF8(t *testing.T) {
	t.Parallel()
	events := []byte{'e', 0xff, 0x00}
	outcome := codexGoldenReviewOutcome(string(events))
	request := exec.ReviewRequest{
		Admission: testRecordedReviewAdmission("run-golden"),
		RunID:     "run-golden", Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
		BaseSHA: outcome.Result.BaseSHA, HeadSHA: outcome.Result.HeadSHA, Workspace: "/workspace",
		Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: codexReviewEpoch,
	}
	requestBody, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(outcome)
	if err != nil {
		t.Fatal(err)
	}
	binding := domain.ReviewRequestRecord{InvocationID: outcome.InvocationID, RunID: request.RunID, Round: 1, BaseSHA: request.BaseSHA, HeadSHA: request.HeadSHA}
	journalBody, journalDigest := testReviewJournalBinding(t, codexReviewTopologyVersion, outcome.InvocationID)
	got, err := DecodeRetainedCodexReview(binding, requestBody, contentaddr.Sum(requestBody), "ready", body, contentaddr.Sum(append([]byte("ready\x00"), body...)), journalBody, journalDigest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Collection.Events, append(events, '\n')) || collectionEvidence(codexReviewProvider{}, *got.Collection) != outcome.CollectionEvidence {
		t.Fatal("retained bytes no longer match their authenticated collection evidence")
	}
}

func TestServableCollectionWithholdsCredential(t *testing.T) {
	t.Parallel()
	decode := func(t *testing.T, events string) CodexReviewSourceOutcome {
		t.Helper()
		outcome := codexGoldenReviewOutcome(events)
		request := exec.ReviewRequest{
			Admission: testRecordedReviewAdmission("run-golden"),
			RunID:     "run-golden", Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
			BaseSHA: outcome.Result.BaseSHA, HeadSHA: outcome.Result.HeadSHA, Workspace: "/workspace",
			Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: codexReviewEpoch,
		}
		requestBody, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(outcome)
		if err != nil {
			t.Fatal(err)
		}
		binding := domain.ReviewRequestRecord{InvocationID: outcome.InvocationID, RunID: request.RunID, Round: 1, BaseSHA: request.BaseSHA, HeadSHA: request.HeadSHA}
		journalBody, journalDigest := testReviewJournalBinding(t, codexReviewTopologyVersion, outcome.InvocationID)
		got, err := DecodeRetainedCodexReview(binding, requestBody, contentaddr.Sum(requestBody), "ready", body, contentaddr.Sum(append([]byte("ready\x00"), body...)), journalBody, journalDigest)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Run("events carry a token", func(t *testing.T) {
		t.Parallel()
		got := decode(t, `{"type":"item","text":"`+"gh"+"p_"+strings.Repeat("A", 36)+`"}`)
		if got.ServableCollection() != nil {
			t.Fatal("retained collection with a credential in events was served")
		}
	})
	t.Run("result carries a token", func(t *testing.T) {
		t.Parallel()
		got := decode(t, `{"type":"turn.completed"}`)
		got.Collection.Result = []byte(`{"findings":[{"explanation":"` + "ya29." + strings.Repeat("R", 40) + `"}]}`)
		if got.ServableCollection() != nil {
			t.Fatal("retained collection with a credential in result was served")
		}
	})
	t.Run("plain output", func(t *testing.T) {
		t.Parallel()
		got := decode(t, `{"type":"turn.completed"}`)
		wantEvents := bytes.Clone(got.Collection.Events)
		wantResult := bytes.Clone(got.Collection.Result)
		served := got.ServableCollection()
		if served != got.Collection {
			t.Fatalf("ServableCollection() = %p, want %p", served, got.Collection)
		}
		if !bytes.Equal(served.Events, wantEvents) || !bytes.Equal(served.Result, wantResult) {
			t.Fatal("plain retained collection bytes changed")
		}
	})
	t.Run("nil collection", func(t *testing.T) {
		t.Parallel()
		if (CodexReviewSourceOutcome{}).ServableCollection() != nil {
			t.Fatal("nil collection returned non-nil")
		}
	})
}

func TestDecodeRetainedCodexReview(t *testing.T) {
	t.Parallel()
	reads := map[string]bool{
		"none": true, "claude": true,
		"fence without binding": true,
	}
	for _, corruption := range []string{
		"none", "request before admission", "request admission", "request legacy",
		"request run", "request round", "request head", "request digest", "outcome digest", "outcome invocation",
		"collection", "provider", "returned admission", "state",
		"claude", "codex v2 topology", "claude binding over codex evidence", "codex binding over claude evidence",
		"binding unknown topology", "binding digest", "binding run", "binding missing", "fence without binding",
		"failure evidence without binding",
	} {
		t.Run(corruption, func(t *testing.T) {
			outcome := codexGoldenReviewOutcome("{}")
			admission := testRecordedReviewAdmission("run-golden")
			topology := codexReviewTopologyVersion
			switch corruption {
			case "claude", "codex binding over claude evidence":
				outcome = claudeGoldenReviewOutcome(`{"type":"result","is_error":false,"result":"reviewed"}`)
				admission = testClaudeReviewAdmission("run-golden")
				if corruption == "claude" {
					topology = claudeReviewTopologyVersion
				}
			case "codex v2 topology":
				topology = "codex_review_read_only_v2"
			case "claude binding over codex evidence":
				topology = claudeReviewTopologyVersion
			case "binding unknown topology":
				topology = "unknown_review_read_only_v1"
			case "failure evidence without binding":
				outcome = codexGoldenReviewOutcome(`{"type":"turn.failed","error":{"message":"configuration invalid"}}`)
				if outcome.Result != nil || outcome.CollectionEvidence == "" {
					t.Fatalf("fixture is not a failure carrying evidence: %+v", outcome)
				}
			case "fence without binding":
				outcome = CodexReviewSourceOutcome{
					InvocationID: outcome.InvocationID, FailureClass: domain.ReviewFailureTransient, Failure: "review stopped",
				}
			}
			bindingRunID := outcome.InvocationID
			if corruption == "binding run" {
				bindingRunID = "review-foreign-1"
			}
			journalBody, journalDigest := testReviewJournalBinding(t, topology, bindingRunID)
			switch corruption {
			case "binding digest":
				journalDigest = contentaddr.Sum([]byte("another binding"))
			case "binding missing", "fence without binding", "failure evidence without binding":
				journalBody, journalDigest = nil, ""
			}
			request := exec.ReviewRequest{
				Admission: admission,
				RunID:     "run-golden", Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
				BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Workspace: "/workspace",
				Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: codexReviewEpoch,
			}
			binding := domain.ReviewRequestRecord{InvocationID: outcome.InvocationID, RunID: request.RunID, Round: 1, BaseSHA: request.BaseSHA, HeadSHA: request.HeadSHA, RequestedAt: request.RequestedAt}
			state := "ready"
			switch corruption {
			case "request legacy":
				request.Instructions = exec.ReviewInstructionBinding{}
			case "request run":
				request.RunID = "foreign"
			case "request round":
				request.Round = 2
			case "request head":
				request.HeadSHA = "foreign"
			case "outcome invocation":
				outcome.InvocationID = "foreign"
			case "collection":
				outcome.Collection.Events = []byte("tampered")
			case "provider":
				outcome.Result.CompletionEvidence, _ = reviewResultEvidence(
					claudeReviewProvider{}, *outcome.Result, outcome.CollectionEvidence)
			case "returned admission":
				outcome.Result.Admission.LineageGroup = "another-lineage"
				outcome.Result.CompletionEvidence, _ = reviewResultEvidence(
					codexReviewProvider{}, *outcome.Result, outcome.CollectionEvidence)
			case "state":
				state = "unknown"
			}
			if corruption == "request admission" {
				request.Admission.Role = domain.RoleImplementer
			}
			requestBody, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if corruption == "request before admission" {
				outcome = codexGoldenReviewOutcome(`{"type":"turn.failed","error":{"message":"configuration invalid"}}`)
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(requestBody, &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "admission")
				if requestBody, err = json.Marshal(fields); err != nil {
					t.Fatal(err)
				}
			}
			body, err := json.Marshal(outcome)
			if err != nil {
				t.Fatal(err)
			}
			requestDigest := contentaddr.Sum(requestBody)
			bodyDigest := contentaddr.Sum(append([]byte(state+"\x00"), body...))
			if corruption == "request digest" {
				requestDigest = "wrong"
			}
			if corruption == "outcome digest" {
				bodyDigest = "wrong"
			}
			got, err := DecodeRetainedCodexReview(binding, requestBody, requestDigest, state, body, bodyDigest, journalBody, journalDigest)
			if !reads[corruption] {
				if err == nil {
					t.Fatal("corrupt retained evidence accepted")
				}
				if strings.Contains(corruption, "binding") {
					if !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
						t.Fatalf("refusal = %v, want %v", err, domain.ErrInvalidReviewCompletionEvidence)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got.Collection == nil) != (outcome.Collection == nil) || got.CollectionEvidence != outcome.CollectionEvidence {
				t.Fatal("retained collection lost")
			}
		})
	}
}

func claudeGoldenReviewOutcome(events string) CodexReviewSourceOutcome {
	source := newFixedReviewSource()
	source.cfg.provider = claudeReviewProvider{}
	req := exec.ReviewRequest{
		Admission:    testClaudeReviewAdmission("run-golden"),
		RunID:        "run-golden",
		BaseSHA:      strings.Repeat("a", 40),
		HeadSHA:      strings.Repeat("b", 40),
		Instructions: testReviewInstructionBinding(),
	}
	return source.normalizeCollection(
		domain.InvocationID("review-golden-1"), req, codexGoldenReviewCollection(events),
	)
}

func testReviewJournalBinding(t *testing.T, topologyVersion string, runID domain.InvocationID) ([]byte, string) {
	t.Helper()
	body, err := json.Marshal(CodexReviewJournalBinding{TopologyVersion: topologyVersion, RunID: string(runID)})
	if err != nil {
		t.Fatal(err)
	}
	return body, contentaddr.Sum(body)
}

func TestDecodeRetainedCodexReviewRequestFacts(t *testing.T) {
	t.Parallel()
	for _, corruption := range []string{"none", "legacy", "evaluated", "run", "round", "base", "head", "time", "digest"} {
		t.Run(corruption, func(t *testing.T) {
			t.Parallel()
			request := exec.ReviewRequest{
				Admission: testRecordedReviewAdmission("run-golden"),
				RunID:     "run-golden", Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
				BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Workspace: "/workspace",
				Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: codexReviewEpoch,
			}
			binding := domain.ReviewRequestRecord{
				InvocationID: "inv-review", RunID: request.RunID, Round: request.Round,
				BaseSHA: request.BaseSHA, HeadSHA: request.HeadSHA,
			}
			switch corruption {
			case "run":
				request.RunID = "other-run"
			case "round":
				request.Round++
			case "base":
				request.BaseSHA = "other-base"
			case "head":
				request.HeadSHA = "other-head"
			case "time":
				request.RequestedAt = time.Time{}
			}
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if corruption == "legacy" || corruption == "evaluated" {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(body, &fields); err != nil {
					t.Fatal(err)
				}
				if corruption == "legacy" {
					delete(fields, "instructions")
				} else {
					fields["evaluated_sha"] = json.RawMessage(`"` + strings.Repeat("c", 40) + `"`)
				}
				if body, err = json.Marshal(fields); err != nil {
					t.Fatal(err)
				}
			}
			digest := contentaddr.Sum(body)
			if corruption == "digest" {
				digest = "wrong"
			}
			got, err := DecodeRetainedCodexReviewRequestFacts(binding, body, digest)
			switch corruption {
			case "none", "legacy":
			case "evaluated":
				if err == nil || !strings.Contains(err.Error(), "evaluated_sha") {
					t.Fatalf("journal naming evaluated_sha = %v, want the strict decode's refusal", err)
				}
				return
			case "time":
				if err == nil {
					t.Fatalf("journal without a request time decoded: %+v", got)
				}
				return
			case "digest":
				if !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
					t.Fatalf("damaged journal = %v, want %v", err, domain.ErrInvalidReviewCompletionEvidence)
				}
				return
			default:
				if !errors.Is(err, domain.ErrParentKeyMismatch) {
					t.Fatalf("journal for another candidate = %v, want %v", err, domain.ErrParentKeyMismatch)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !got.RequestedAt.Equal(codexReviewEpoch) {
				t.Fatalf("requested at = %s, want %s", got.RequestedAt, codexReviewEpoch)
			}
			got.RequestedAt = time.Time{}
			if got != binding {
				t.Fatalf("facts = %+v, want %+v", got, binding)
			}
		})
	}
}
