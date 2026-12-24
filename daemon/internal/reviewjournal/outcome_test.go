package reviewjournal

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func TestCodexReviewReplayCannotTurnTerminalFailureIntoCleanResult(t *testing.T) {
	t.Parallel()
	outcome := codexGoldenReviewOutcome(`{"type":"turn.completed"}`)
	outcome.Collection.Events = []byte(`{"type":"turn.failed","error":{"message":""}}`)
	outcome.CollectionEvidence = CollectionEvidence(CodexReviewReading{}, *outcome.Collection)
	outcome.Result.CompletionEvidence, _ = reviewResultEvidence(CodexReviewReading{}, *outcome.Result, outcome.CollectionEvidence)
	if err := outcome.VerifyCompletionEvidence(CodexReviewReading{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Fatalf("terminal failure accepted as a clean replay: %v", err)
	}
}

func codexGoldenReviewCollection(events string) CodexReviewCollection {
	return CodexReviewCollection{
		ExitStatus: 0,
		Result: []byte(`{"findings":[{"severity":"P2","location":` +
			`{"path":"main.go","start_line":10,"end_line":12},` +
			`"explanation":"re-derive the approval instead of trusting the stored bit"}]}`),
		Events:              []byte(events + "\n"),
		ConfigurationDigest: newFixedReviewSource().configurationDigest,
	}
}

func codexGoldenReviewOutcome(events string) CodexReviewSourceOutcome {
	source := newFixedReviewSource()
	req := exec.ReviewRequest{
		Admission:    testRecordedReviewAdmission("run-golden"),
		RunID:        "run-golden",
		BaseSHA:      strings.Repeat("a", 40),
		HeadSHA:      strings.Repeat("b", 40),
		Instructions: testReviewInstructionBinding(),
	}
	return source.normalizeCollection(
		domain.InvocationID("review-golden-1"), req, codexGoldenReviewCollection(events),
	)
}

func TestCodexReviewSourceOutcomeRejectsFindingCorruption(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	source := newFixedReviewSource()
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Workspace: "/candidate",
		Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(), RequestedAt: now,
	}
	outcome := source.normalizeCollection("review-invocation-1", request, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P1","location":{"path":"main.go","start_line":1,"end_line":1},"explanation":"unsafe"}]}`),
		ConfigurationDigest: source.configurationDigest,
	})
	if err := outcome.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := outcome.VerifyCompletionEvidence(CodexReviewReading{}); err != nil {
		t.Fatal(err)
	}
	finding := outcome.Result.Findings[0]
	outcome.Result.Findings = []domain.Finding{finding, finding}
	if err := outcome.Validate(); !errors.Is(err, domain.ErrFindingsNotCanonical) {
		t.Fatalf("outcome repeating a finding = %v, want ErrFindingsNotCanonical", err)
	}
	outcome.Result.Findings = nil
	if err := outcome.VerifyCompletionEvidence(CodexReviewReading{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Fatalf("corrupted outcome validation = %v", err)
	}
}

func TestCodexReviewOutcomeEvidenceGate(t *testing.T) {
	t.Parallel()
	t.Run("missing retained collection is refused", func(t *testing.T) {
		outcome := codexGoldenReviewOutcome(`{"type":"turn.completed"}`)
		outcome.Collection = nil
		if err := outcome.Validate(); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
			t.Fatalf("validate without retained collection = %v, want ErrInvalidReviewCompletionEvidence", err)
		}
	})

	t.Run("tampered transcript fails verify", func(t *testing.T) {
		outcome := codexGoldenReviewOutcome(`{"type":"turn.completed","usage":{"input_tokens":7}}`)
		if err := outcome.VerifyCompletionEvidence(CodexReviewReading{}); err != nil {
			t.Fatalf("baseline verify = %v", err)
		}
		tampered := *outcome.Collection
		tampered.Events = bytes.Clone(tampered.Events)
		tampered.Events[0]++
		outcome.Collection = &tampered
		if err := outcome.VerifyCompletionEvidence(CodexReviewReading{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
			t.Fatalf("verify after one-byte edit = %v, want ErrInvalidReviewCompletionEvidence", err)
		}
	})

	t.Run("round-trips through the persistence codec", func(t *testing.T) {
		outcome := codexGoldenReviewOutcome(`{"type":"turn.completed","usage":{"input_tokens":7}}`)
		body, err := json.Marshal(outcome)
		if err != nil {
			t.Fatal(err)
		}
		var decoded CodexReviewSourceOutcome
		if err := strictjson.Decode(
			body, &decoded, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			t.Fatalf("decode persisted outcome: %v", err)
		}
		if err := errors.Join(
			decoded.Validate(), decoded.VerifyCompletionEvidence(CodexReviewReading{}),
		); err != nil {
			t.Fatalf("decoded outcome failed to resolve its evidence: %v", err)
		}
	})
}

func TestCodexReviewOutcomeGolden(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		golden string
		events string
	}{
		{
			"with usage", "codex-review-outcome-result",
			`{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":300,"output_tokens":450}}`,
		},
		{"without usage", "codex-review-outcome-no-usage", `{"type":"turn.completed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome := codexGoldenReviewOutcome(tc.events)
			if err := errors.Join(
				outcome.Validate(), outcome.VerifyCompletionEvidence(CodexReviewReading{}),
			); err != nil {
				t.Fatalf("golden outcome is not self-consistent: %v", err)
			}
			body, err := json.MarshalIndent(outcome, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, tc.golden, append(body, '\n'))
		})
	}
}

func TestCodexReviewRetainedCollectionKeepsInvalidUTF8ThroughThePersistenceCodec(t *testing.T) {
	t.Parallel()
	outcome := codexGoldenReviewOutcome(`{"type":"turn.completed"}` + "\n\xff\xfe stderr\n")
	body, err := json.Marshal(outcome)
	if err != nil {
		t.Fatal(err)
	}
	var decoded CodexReviewSourceOutcome
	if err := strictjson.Decode(body, &decoded, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		t.Fatal(err)
	}
	if err := decoded.VerifyCompletionEvidence(CodexReviewReading{}); err != nil {
		t.Fatalf("decoded outcome with invalid UTF-8 no longer resolves its evidence: %v", err)
	}
}

func TestCodexReviewOutcomeValidateRefusesOverlappingOrMalformedTerminalPayloads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*CodexReviewSourceOutcome)
		want error
	}{
		{"result with a failure class", func(o *CodexReviewSourceOutcome) { o.FailureClass = domain.ReviewFailureTransient }, domain.ErrParentKeyMismatch},
		{"result with a failure message", func(o *CodexReviewSourceOutcome) { o.Failure = "also failed" }, domain.ErrParentKeyMismatch},
		{"result with an abort", func(o *CodexReviewSourceOutcome) { o.AbortRequired = true }, domain.ErrParentKeyMismatch},
		{"failure with an unknown class", func(o *CodexReviewSourceOutcome) {
			o.Result, o.FailureClass, o.Failure = nil, "unknown", "failed"
		}, domain.ErrInvalidReviewFailureClass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outcome := codexGoldenReviewOutcome(`{"type":"turn.completed"}`)
			tc.edit(&outcome)
			if err := outcome.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCodexReviewRetainedCollectionStaysInsideTheBoundsCollectionAdmits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*CodexReviewRetainedCollection)
	}{
		{"negative exit status", func(c *CodexReviewRetainedCollection) { c.ExitStatus = -1 }},
		{"exit status past a byte", func(c *CodexReviewRetainedCollection) { c.ExitStatus = 256 }},
		{"transcript over the export cap", func(c *CodexReviewRetainedCollection) {
			c.Events = bytes.Repeat([]byte("x"), MaxReviewEventsBytes+1)
		}},
		{"result over the export cap", func(c *CodexReviewRetainedCollection) {
			c.Result = bytes.Repeat([]byte("x"), MaxReviewResultBytes+1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outcome := codexGoldenReviewOutcome(`{"type":"turn.completed"}`)
			retained := *outcome.Collection
			tc.edit(&retained)
			outcome.Collection = &retained
			if err := outcome.Validate(); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
				t.Fatalf("Validate = %v, want ErrInvalidReviewCompletionEvidence", err)
			}
		})
	}
}

func TestCodexReviewTerminalFailureOverridesEmptyFindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, events string
		status       int
		failure      domain.ReviewFailureClass
	}{
		{"empty failure message", `{"type":"turn.failed","error":{"message":""}}`, 0, domain.ReviewFailureTransient},
		{"unfinished turn", `{"type":"turn.started"}`, 0, domain.ReviewFailureTransient},
		{"configuration failure", `{"type":"turn.failed","error":{"message":"configuration invalid"}}`, 0, domain.ReviewFailureConfiguration},
		{"failure after completion", "{\"type\":\"turn.completed\"}\n{\"type\":\"turn.failed\"}", 0, domain.ReviewFailureTransient},
		{"recovered failure", "{\"type\":\"turn.failed\"}\n{\"type\":\"turn.completed\"}", 0, ""},
		{"recovered tool error", "{\"type\":\"item.completed\",\"item\":{\"type\":\"command_execution\",\"exit_code\":128}}\n{\"type\":\"turn.completed\"}", 0, ""},
		{"clean completion", `{"type":"turn.completed"}`, 0, ""},
		{"nonzero beats completion", `{"type":"turn.completed"}`, 1, domain.ReviewFailureTransient},
		{"workspace preflight failure", "fatal: cannot change to bound workspace: Permission denied\n", CodexReviewAccessFailureExitStatus, domain.ReviewFailureConfiguration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := newFixedReviewSource()
			req := exec.ReviewRequest{
				Admission: testReviewAdmission("run-terminal"), RunID: "run-terminal",
				BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Instructions: testReviewInstructionBinding(),
			}
			collection := CodexReviewCollection{
				ExitStatus: tc.status, Result: []byte(`{"findings":[]}`), Events: []byte(tc.events),
				ConfigurationDigest: source.configurationDigest,
			}
			outcome := source.normalizeCollection("review-terminal", req, collection)
			if outcome.FailureClass != tc.failure || (outcome.Result == nil) != (tc.failure != "") {
				t.Fatalf("failure=%q result present=%t", outcome.FailureClass, outcome.Result != nil)
			}
			if outcome.Result != nil && len(outcome.Result.Findings) != 0 {
				t.Fatal("clean result invented findings")
			}
			body, err := json.Marshal(outcome)
			if err != nil {
				t.Fatal(err)
			}
			var restored CodexReviewSourceOutcome
			if err := json.Unmarshal(body, &restored); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(restored.Validate(), restored.VerifyCompletionEvidence(CodexReviewReading{})); err != nil {
				t.Fatal(err)
			}
			if restored.Collection == nil || !bytes.Equal(restored.Collection.Events, collection.Events) ||
				!bytes.Equal(restored.Collection.Result, collection.Result) || restored.Collection.ExitStatus != tc.status {
				t.Fatal("persistence lost the authenticated completion bytes")
			}
			restored.Collection.Events = append(restored.Collection.Events, '\n')
			if err := restored.VerifyCompletionEvidence(CodexReviewReading{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
				t.Fatalf("changed failure/success bytes accepted: %v", err)
			}
		})
	}
}
