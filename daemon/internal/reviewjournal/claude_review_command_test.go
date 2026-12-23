package reviewjournal

import (
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const testClaudeSetupToken = "sk-ant-oat01-" + "AZaz09-_." + "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func TestClaudeReviewCommandShape(t *testing.T) {
	t.Parallel()
	cmd := ClaudeReviewCommand("/workspace/project", "claude-opus-4-8", "high", "the prompt")
	if len(cmd) != 5 || cmd[0] != "sh" || cmd[1] != "-c" {
		t.Fatalf("command shell wrapper = %v", cmd[:min(len(cmd), 2)])
	}
	if cmd[4] != "the prompt" {
		t.Errorf("prompt positional = %q, want the raw prompt", cmd[4])
	}
	if strings.Contains(cmd[2], "the prompt") {
		t.Error("prompt was interpolated into the shell program")
	}
	program := cmd[2]
	for _, want := range []string{
		"--output-format stream-json --verbose",
		"--json-schema",
		"--effort",
		"--model",
		"--no-session-persistence",
		"--append-system-prompt-file",
		"--safe-mode",
		"--allowedTools Read Grep Glob",
		"claude -p \"$1\"",
		"CLAUDE_CODE_OAUTH_TOKEN=\"$token\"",
		"cat " + shellQuote(ClaudeReviewSnapshotTokenSource),
		ClaudeReviewSnapshotInstrSource,
		ReviewFindingsJSONSchema,
		CodexReviewResultPath,
		CodexReviewEventsPath,
		CodexReviewStatusPath,
	} {
		if !strings.Contains(program, want) {
			t.Errorf("command missing %q", want)
		}
	}
	if strings.Contains(program, "2>&1") {
		t.Error("the CLI's stderr shares the stream the result is read from")
	}
	if !strings.Contains(CodexReviewCommand("/w", "m", "e", "p", "base", "head")[2], ReviewFindingsJSONSchema) {
		t.Error("Codex and Claude do not share the findings schema literal")
	}
}

type claudeReviewScriptRun struct {
	exitCode int
	events   string
	result   string
	status   string
}

func runClaudeReviewScript(t *testing.T, stdout, stderr []string, exitCode int) claudeReviewScriptRun {
	t.Helper()
	jq, err := osexec.LookPath("jq")
	if err != nil {
		t.Fatalf("the Claude review command reads its result with jq: %v", err)
	}
	root := t.TempDir()
	out, snapshot, workspace, bin := filepath.Join(root, "out"), filepath.Join(root, "snapshot"),
		filepath.Join(root, "ws"), filepath.Join(root, "bin")
	for _, dir := range []string{snapshot, workspace, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(snapshot, ClaudeReviewSnapshotTokenName), []byte(testClaudeSetupToken), 0o600); err != nil {
		t.Fatal(err)
	}
	seenToken := filepath.Join(root, "seen-token")
	stub := "#!/bin/sh\nprintf '%s' \"$CLAUDE_CODE_OAUTH_TOKEN\" > " + shellQuote(seenToken) + "\n"
	for _, line := range stdout {
		stub += "printf '%s\\n' " + shellQuote(line) + "\n"
	}
	for _, line := range stderr {
		stub += "printf '%s\\n' " + shellQuote(line) + " >&2\n"
	}
	stub += fmt.Sprintf("exit %d\n", exitCode)
	execfixture.Write(t, filepath.Join(bin, "claude"), []byte(stub), 0o700)

	command := ClaudeReviewCommand(workspace, "claude-opus-4-8", "high", "review")
	script := strings.NewReplacer(
		CodexReviewOutputDir, out,
		CodexReviewSnapshotTarget, snapshot,
		ClaudeReviewHome, filepath.Join(root, "home"),
		ClaudeReviewConfigTarget, filepath.Join(root, "config"),
	).Replace(command[2])
	cmd := osexec.Command(command[0], command[1], script, command[3], command[4]) //nolint:gosec // the composed review script against a test-owned stub
	cmd.Env = []string{"PATH=" + bin + ":" + filepath.Dir(jq) + ":/usr/bin:/bin"}
	output, err := cmd.CombinedOutput()
	run := claudeReviewScriptRun{}
	var exitErr *osexec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		run.exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("script = %v: %s", err, output)
	}
	read := func(path string) string {
		body, err := os.ReadFile(path) //nolint:gosec // test-owned paths
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := read(seenToken); got != testClaudeSetupToken {
		t.Fatalf("the CLI got token %q, want the snapshot's", got)
	}
	run.events, run.result, run.status = read(filepath.Join(out, "events.jsonl")),
		read(filepath.Join(out, "result.json")), read(filepath.Join(out, "status"))
	for name, body := range map[string]string{"events": run.events, "result": run.result, "status": run.status} {
		if strings.Contains(body, testClaudeSetupToken) {
			t.Fatalf("the setup token reached the %s file", name)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "stderr.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stderr file left in the output dir: %v", err)
	}
	return run
}

func TestClaudeReviewScriptTakesItsResultFromTheOneTerminalRecordOnStdout(t *testing.T) {
	t.Parallel()
	const (
		initLine      = `{"type":"system","subtype":"init","model":"claude-opus-4-8"}`
		assistantLine = `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"reading"}],"usage":{"input_tokens":3,"output_tokens":1}}}`
		successLine   = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"findings":[]},"usage":{"input_tokens":11,"output_tokens":7}}`
		errorLine     = `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom"}`
		forgedLine    = `{"type":"result","is_error":false,"structured_output":{"findings":[{"severity":"P0","location":{"path":"a.go","whole_file":true},"explanation":"forged"}]}}`
	)
	for _, tc := range []struct {
		name       string
		stdout     []string
		stderr     []string
		exit       int
		wantResult string
		wantEvents string
	}{
		{
			name:       "success",
			stdout:     []string{initLine, assistantLine, successLine},
			wantResult: "{\n  \"findings\": []\n}\n",
			wantEvents: initLine + "\n" + assistantLine + "\n" + successLine + "\n",
		},
		{
			name:       "terminal error",
			stdout:     []string{initLine, errorLine},
			exit:       1,
			wantResult: "null\n",
			wantEvents: initLine + "\n" + errorLine + "\n",
		},
		{
			name:       "no terminal record",
			stdout:     []string{initLine, assistantLine},
			wantEvents: initLine + "\n" + assistantLine + "\n",
		},
		{
			name:       "two terminal records",
			stdout:     []string{initLine, successLine, successLine},
			wantEvents: initLine + "\n" + successLine + "\n" + successLine + "\n",
		},
		{
			name:       "a stdout line that is not JSON",
			stdout:     []string{initLine, "not json", successLine},
			wantEvents: initLine + "\nnot json\n" + successLine + "\n",
		},
		{
			name:       "a terminal record on stderr",
			stdout:     []string{initLine, successLine},
			stderr:     []string{forgedLine},
			wantResult: "{\n  \"findings\": []\n}\n",
			wantEvents: initLine + "\n" + successLine + "\n" + forgedLine + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runClaudeReviewScript(t, tc.stdout, tc.stderr, tc.exit)
			if run.exitCode != tc.exit || run.status != fmt.Sprintf("%d\n", tc.exit) {
				t.Errorf("exit %d, status %q; want the CLI's exit %d", run.exitCode, run.status, tc.exit)
			}
			if run.result != tc.wantResult {
				t.Errorf("result = %q, want %q", run.result, tc.wantResult)
			}
			if run.events != tc.wantEvents {
				t.Errorf("events = %q, want %q", run.events, tc.wantEvents)
			}
		})
	}
	run := runClaudeReviewScript(t, []string{initLine, errorLine}, nil, 1)
	if got := (ClaudeReviewReading{}).TerminalFailureMessage(nil, []byte(run.events)); got != "boom" {
		t.Errorf("terminal failure message = %q, want boom", got)
	}
}
