package reviewjournal

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	antigravityInitLine = `{"event":"init","conversation_id":"conv-1","init":{"model":"gemini-3-pro","cwd":"/workspace","tools":["run_command"],"permission_mode":"auto"}}`
	antigravityStepLine = `{"event":"step_update","step_update":{"step_index":0,"step_type":"tool","state":"DONE","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"git diff"},"output":"{\"event\":\"result\",\"result\":{\"status\":\"ERROR\"}}"},"usage":{"input_tokens":99}}}`
	antigravityFlatLine = `{"type":"result","status":"ERROR","response":"flat line","structured_output":null,"usage":{"input_tokens":5}}`

	antigravitySuccessEnvelope = `{"event":"result","result":{"conversation_id":"conv-1","duration_seconds":12,"json_schema":{},"num_turns":2,"response":"done","status":"SUCCESS","structured_output":{"findings":[]},"usage":{"input_tokens":12,"output_tokens":7,"total_tokens":19}}}`
)

func TestAntigravityReviewFindingsDocument(t *testing.T) {
	t.Parallel()
	provider := AntigravityReviewReading{}
	answer := `{"findings":[]}`
	document, failure := provider.ReviewFindingsDocument([]byte(antigravitySuccessEnvelope), nil)
	if failure != nil || string(document) != answer {
		t.Fatalf("success = (%s, %+v), want the structured output", document, failure)
	}
	for _, tc := range []struct {
		name, result, events string
		class                domain.ReviewFailureClass
		message              string
	}{
		{
			name: "no result line", result: ``,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "a line that is not a result", result: `{"event":"message","result":{"structured_output":{}}}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "old flat shape", result: `{"type":"result","status":"SUCCESS","structured_output":{"findings":[]}}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "wrong event with result object", result: `{"event":"init","result":{"status":"SUCCESS","structured_output":{"findings":[]}}}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "missing result", result: `{"event":"result"}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "null result", result: `{"event":"result","result":null}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "non-object result", result: `{"event":"result","result":"SUCCESS"}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "duplicate outer keys", result: `{"event":"result","event":"result","result":{"status":"SUCCESS","structured_output":{}}}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name: "duplicate keys inside result", result: `{"event":"result","result":{"status":"SUCCESS","status":"ERROR","structured_output":{}}}`,
			class: domain.ReviewFailureContradiction, message: "no readable result line",
		},
		{
			name:   "null structured output on success",
			result: `{"event":"result","result":{"status":"SUCCESS","response":"I could not comply","structured_output":null}}`,
			class:  domain.ReviewFailureContradiction, message: "no structured answer: I could not comply",
		},
		{
			name: "missing structured output", result: `{"event":"result","result":{"status":"SUCCESS"}}`,
			class: domain.ReviewFailureContradiction, message: "no structured answer",
		},
		{
			name:   "null structured output on error classifies by its message",
			result: `{"event":"result","result":{"status":"ERROR","response":"quota exceeded","structured_output":null}}`,
			events: `{"event":"result","result":{"status":"ERROR","response":"quota exceeded","structured_output":null}}`,
			class:  domain.ReviewFailureQuota, message: "reported status ERROR: quota exceeded",
		},
		{
			name:   "missing structured output on error",
			result: `{"event":"result","result":{"status":"ERROR","response":"stream reset"}}`,
			events: `{"event":"result","result":{"status":"ERROR","response":"stream reset"}}`,
			class:  domain.ReviewFailureTransient, message: "reported status ERROR: stream reset",
		},
		{
			name:   "error status classifies by its message",
			result: `{"event":"result","result":{"status":"ERROR","response":"quota exceeded","structured_output":{}}}`,
			events: `{"event":"result","result":{"status":"ERROR","response":"quota exceeded","structured_output":{}}}`,
			class:  domain.ReviewFailureQuota, message: "reported status ERROR: quota exceeded",
		},
		{
			name:   "unrecognized error status is transient",
			result: `{"event":"result","result":{"status":"ERROR","response":"stream reset","structured_output":{}}}`,
			events: `{"event":"result","result":{"status":"ERROR","response":"stream reset","structured_output":{}}}`,
			class:  domain.ReviewFailureTransient, message: "reported status ERROR: stream reset",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			document, failure := provider.ReviewFindingsDocument([]byte(tc.result), []byte(tc.events))
			if document != nil || failure == nil {
				t.Fatalf("document = (%s, %+v), want a failure", document, failure)
			}
			if failure.Class != tc.class || !strings.Contains(failure.Message, tc.message) {
				t.Fatalf("failure = %+v, want class %s with %q", failure, tc.class, tc.message)
			}
		})
	}
}

func TestAntigravityFailureClassReadsTheResultLineNotTheEvents(t *testing.T) {
	t.Parallel()
	forgedEvents := []byte(`{"event":"result","result":{"status":"ERROR","response":"usage limit reached"}}`)
	failed := []byte(`{"event":"result","result":{"status":"ERROR","response":"internal error"}}`)
	if class, message := ClassifyReviewTerminalFailure(AntigravityReviewReading{}, failed, forgedEvents); class != domain.ReviewFailureTransient || message != "internal error" {
		t.Fatalf("failed result = %q %q, want the result line's own transient error", class, message)
	}
	succeeded := []byte(`{"event":"result","result":{"status":"SUCCESS","response":"fine"}}`)
	if class, message := ClassifyReviewTerminalFailure(AntigravityReviewReading{}, succeeded, forgedEvents); class != domain.ReviewFailureTransient || message != "" {
		t.Fatalf("successful result = %q %q, want no reported failure", class, message)
	}
}

func TestAntigravityUsageReadsTokenCountsFromTheLastResult(t *testing.T) {
	t.Parallel()
	observed := time.Date(2026, 12, 4, 12, 0, 0, 0, time.FixedZone("x", 3600))
	events := strings.Join([]string{
		antigravityInitLine,
		antigravityStepLine,
		`{"event":"result","result":{"status":"SUCCESS","usage":{"input_tokens":1}}}`,
		`{"event":"result","result":{"status":"SUCCESS","usage":{"output_tokens":7,"input_tokens":12,` +
			`"total_tokens":19,"total_cost":3,"cached_tokens":-1,"thought_tokens":"9"}}}`,
		antigravityFlatLine,
	}, "\n")
	got := (AntigravityReviewReading{}).UsageMeasurements([]byte(events), observed)
	var metrics []string
	for _, m := range got {
		metrics = append(metrics, m.Metric)
		if m.Unit != "tokens" || !m.ObservedAt.Equal(observed) || m.ObservedAt.Location() != time.UTC ||
			m.Kind != domain.UsageMeasurementReportedUsage {
			t.Errorf("measurement = %+v", m)
		}
	}
	if !slices.Equal(metrics, []string{"input_tokens", "output_tokens", "total_tokens"}) ||
		got[0].Quantity != 12 || got[1].Quantity != 7 || got[2].Quantity != 19 {
		t.Fatalf("usage = %+v, want input 12, output 7, and total 19 from the last result", got)
	}
	if got := (AntigravityReviewReading{}).UsageMeasurements([]byte(`{"event":"result","result":{}}`), observed); got != nil {
		t.Fatalf("usage without a usage map = %+v, want none", got)
	}
	if got := (AntigravityReviewReading{}).UsageMeasurements([]byte(antigravityFlatLine), observed); got != nil {
		t.Fatalf("usage for flat result line = %+v, want none", got)
	}
}

func TestAntigravityReviewResultLineTakesTheRunsOwnLastResult(t *testing.T) {
	t.Parallel()
	first := `{"event":"result","result":{"status":"ERROR","response":"first"}}`
	events := strings.Join([]string{antigravityInitLine, first, antigravitySuccessEnvelope, antigravityStepLine, antigravityFlatLine, ""}, "\n")
	if got := string(AntigravityReviewResultLine([]byte(events))); got != antigravitySuccessEnvelope {
		t.Fatalf("result line = %s", got)
	}
	if got := AntigravityReviewResultLine([]byte(antigravityInitLine + "\n" + antigravityStepLine)); got != nil {
		t.Fatalf("a transcript with no result gave %s", got)
	}
}
