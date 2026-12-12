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
