package reviewjournal

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestClaudeReviewCollectionEnvelope(t *testing.T) {
	t.Parallel()
	source := testClaudeReviewSourceForCollection()
	id := domain.InvocationID("review-run-1-1")
	req := exec.ReviewRequest{Admission: testClaudeReviewAdmission("run-1"), RunID: "run-1", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40)}

	valid := source.normalizeCollection(id, req, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P1","location":{"path":"a.go","start_line":3,"end_line":5},"explanation":"x"}]}`),
		ConfigurationDigest: source.configurationDigest,
	})
	if valid.Result == nil {
		t.Fatalf("valid Claude envelope produced no result: %+v", valid)
	}
	if !valid.Result.Admission.Equal(req.Admission) {
		t.Errorf("result admission = %+v, want the request's", valid.Result.Admission)
	}
	if len(valid.Result.Findings) != 1 || valid.Result.Findings[0].Source != "claude_local" ||
		valid.Result.Findings[0].Severity != domain.FindingSeverity("P1") {
		t.Errorf("finding = %+v, want one claude_local P1", valid.Result.Findings)
	}

	wholeFile := source.normalizeCollection(id, req, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P2","location":{"path":"old.go","whole_file":true},"explanation":"file removed"}]}`),
		ConfigurationDigest: source.configurationDigest,
	})
	if wholeFile.Result == nil || len(wholeFile.Result.Findings) != 1 {
		t.Fatalf("whole-file Claude envelope produced no result: %+v", wholeFile)
	}
	if loc := wholeFile.Result.Findings[0].Location; loc == nil ||
		loc.Path != "old.go" || loc.StartLine != 0 || loc.EndLine != 0 {
		t.Errorf("whole-file location = %+v, want {old.go 0 0}", wholeFile.Result.Findings[0].Location)
	}

	for _, tc := range []struct {
		name   string
		result string
	}{
		{"out-of-domain severity", `{"findings":[{"severity":"P9","location":{"path":"a.go","start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"unmarked (0,0)", `{"findings":[{"severity":"P1","location":{"path":"a.go","start_line":0,"end_line":0},"explanation":"x"}]}`},
		{"whole-file marker with a line range", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":true,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"false whole-file marker", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":false,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"explicit null whole-file marker", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":null,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"non-boolean whole-file marker", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":1,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"malformed json", `{"findings":`},
	} {
		outcome := source.normalizeCollection(id, req, CodexReviewCollection{Result: []byte(tc.result)})
		if outcome.Result != nil || outcome.FailureClass != domain.ReviewFailureContradiction {
			t.Errorf("%s: outcome = %+v, want a contradiction failure", tc.name, outcome)
		}
	}

	for _, tc := range []struct {
		name   string
		events string
		want   domain.ReviewFailureClass
	}{
		{
			"quota", `{"type":"result","is_error":true,"result":"rate limit exceeded"}`,
			domain.ReviewFailureQuota,
		},
		{
			"authentication", `{"type":"result","is_error":true,"result":"authentication failed"}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"non-error envelope is not classification authority",
			`{"type":"result","is_error":false,"result":"quota exceeded"}`,
			domain.ReviewFailureTransient,
		},
	} {
		t.Run("terminal "+tc.name, func(t *testing.T) {
			failed := source.normalizeCollection(id, req, CodexReviewCollection{
				Events: []byte(tc.events + "\n"), ExitStatus: 1,
			})
			if failed.Result != nil || failed.FailureClass != tc.want {
				t.Errorf("terminal envelope = %+v, want %s failure", failed, tc.want)
			}
		})
	}
}

func TestClaudeReviewOutcomeValidationProviderAware(t *testing.T) {
	t.Parallel()
	source := testClaudeReviewSourceForCollection()
	id := domain.InvocationID("review-run-1-1")
	req := exec.ReviewRequest{
		Admission: testClaudeReviewAdmission("run-1"),
		RunID:     "run-1", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Instructions: exec.ReviewInstructionBinding{ResultDigest: domain.Digest(contentaddr.Sum([]byte("instr")))},
	}
	outcome := source.normalizeCollection(id, req, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P2","location":{"path":"a.go","start_line":1,"end_line":1},"explanation":"y"}]}`),
		ConfigurationDigest: source.configurationDigest,
	})
	if outcome.Result == nil {
		t.Fatalf("expected a Claude result: %+v", outcome)
	}
	if err := outcome.Validate(); err != nil {
		t.Fatalf("Claude outcome failed shape validation: %v", err)
	}
	if err := outcome.VerifyCompletionEvidence(ClaudeReviewReading{}); err != nil {
		t.Fatalf("Claude outcome failed provider-aware validation: %v", err)
	}
	if err := outcome.VerifyCompletionEvidence(CodexReviewReading{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Errorf("Claude result accepted under the Codex trusted provider: %v", err)
	}
	renamed := outcome
	other := *outcome.Result
	other.Admission.LineageGroup = "openai"
	renamed.Result = &other
	if err := renamed.VerifyCompletionEvidence(ClaudeReviewReading{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Errorf("renamed row self-validated: %v", err)
	}
	other.CompletionEvidence, _ = reviewResultEvidence(ClaudeReviewReading{}, other, renamed.CollectionEvidence)
	if err := renamed.VerifyCompletionEvidence(ClaudeReviewReading{}); err != nil {
		t.Fatalf("recomputed evidence: %v", err)
	}
	if err := renamed.verifyReturnedAdmission(req); !errors.Is(err, domain.ErrReviewAdmissionMismatch) {
		t.Errorf("recomputed row named another agent than its request: %v", err)
	}
	if err := outcome.verifyReturnedAdmission(req); err != nil {
		t.Errorf("the request's own admission was refused: %v", err)
	}
}
