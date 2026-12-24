package runnerio

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestJudgeClaudeAnswer(t *testing.T) {
	t.Parallel()
	const (
		pass = `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"OK",` +
			`"total_cost_usd":0.0213,"usage":{"input_tokens":9,"output_tokens":4},` +
			`"modelUsage":{"claude-fable-5-1[1m]":{"outputTokens":4}}}`
		refusedModel = `{"type":"result","subtype":"success","is_error":true,"duration_ms":812,"num_turns":1,` +
			`"result":"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",` +
			`\"message\":\"claude-fable-5-1 is not available in this version of Claude Code: version 2.1.251 or newer is required\"}}",` +
			`"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0},"modelUsage":{}}`
	)
	for _, tc := range []struct {
		name           string
		model          string
		stdout, stderr string
		exitStatus     int
		wantPass       bool
		wantRefusal    string
	}{
		{name: "pass", model: "claude-fable-5-1", stdout: pass, wantPass: true},
		{
			name: "refused model", model: "claude-fable-5-1", stdout: refusedModel, exitStatus: 1,
			wantRefusal: "version 2.1.251 or newer is required",
		},
		{
			name: "refused effort", model: "claude-fable-5-1", exitStatus: 1,
			stdout:      `{"type":"result","is_error":true,"result":"API Error: 400 effort 'max' is not supported by this model"}`,
			wantRefusal: "effort 'max' is not supported",
		},
		{
			name: "substituted model", model: "claude-opus-5-5", stdout: pass,
			wantRefusal: `answered with ["claude-fable-5-1[1m]"], not "claude-opus-5-5"`,
		},
		{
			name: "unstructured refusal on stderr", model: "claude-fable-5-1", exitStatus: 1,
			stderr:      "error: unknown option '--safe-mode'\n",
			wantRefusal: "unknown option '--safe-mode'",
		},
		{
			name: "nonzero exit with a clean envelope", model: "claude-fable-5-1", stdout: pass, exitStatus: 2,
			wantRefusal: "exited 2",
		},
		{
			name: "no output at all", model: "claude-fable-5-1", exitStatus: 127,
			wantRefusal: "exited 127 with no error message",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			passed, refusal, _ := JudgeClaudeAnswer(tc.model, []byte(tc.stdout), tc.exitStatus)
			if passed != tc.wantPass {
				t.Fatalf("passed = %v, want %v (refusal %q)", passed, tc.wantPass, refusal)
			}
			if tc.wantPass {
				if refusal != "" {
					t.Fatalf("a pass carries a refusal: %q", refusal)
				}
				return
			}
			got := ProbeRefusal(refusal, []byte(tc.stdout), []byte(tc.stderr), tc.exitStatus)
			if !strings.Contains(got, tc.wantRefusal) {
				t.Fatalf("refusal = %q, want it to contain %q", got, tc.wantRefusal)
			}
		})
	}
}

func TestJudgeClaudeAnswerReportsUsage(t *testing.T) {
	t.Parallel()
	passed, _, usage := JudgeClaudeAnswer("m", []byte(
		`{"type":"result","is_error":false,"total_cost_usd":0.0213,"usage":{"input_tokens":9,"output_tokens":4},"modelUsage":{"m":{}}}`,
	), 0)
	if !passed || usage.InputTokens == nil || *usage.InputTokens != 9 ||
		usage.OutputTokens == nil || *usage.OutputTokens != 4 || usage.CostUSD == nil || *usage.CostUSD != "0.0213" {
		t.Fatalf("usage = %+v, passed %t", usage, passed)
	}
}

func TestProbeRefusalStaysInBoundsOnARuneBoundary(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", ProbeRefusalCap)
	for name, tc := range map[string]struct {
		refusal, stderr, wantPrefix string
	}{
		"stderr keeps its tail":        {stderr: long, wantPrefix: "é"},
		"envelope text keeps its head": {refusal: "a" + long, wantPrefix: "aé"},
	} {
		t.Run(name, func(t *testing.T) {
			got := ProbeRefusal(tc.refusal, nil, []byte(tc.stderr), 1)
			if len(got) > ProbeRefusalCap || !utf8.ValidString(got) ||
				strings.ContainsRune(got, utf8.RuneError) || !strings.HasPrefix(got, tc.wantPrefix) {
				t.Fatalf("refusal is %d bytes, valid %t", len(got), utf8.ValidString(got))
			}
		})
	}
}

func TestFirstLineReadsTheCLIBuild(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"2.1.282 (Claude Code)\n":           "2.1.282 (Claude Code)",
		"\ncodex-cli 0.162.1 \nsecond line": "codex-cli 0.162.1",
		"":                                  "",
	} {
		if got := FirstLine([]byte(in)); got != want {
			t.Errorf("FirstLine(%q) = %q, want %q", in, got, want)
		}
	}
}
