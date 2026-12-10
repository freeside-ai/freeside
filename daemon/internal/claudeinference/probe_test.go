package claudeinference

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

func probeScript(body, status string) string {
	return `if [ "$1" = --version ]; then
  test -z "$CLAUDE_CODE_OAUTH_TOKEN$CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" || exit 9
  (: <&3) 2>/dev/null && exit 9
  echo '2.1.267 (Claude Code)'
  exit 0
fi
test -z "$CLAUDE_CODE_OAUTH_TOKEN" || exit 2
test "$CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" = 3 || exit 2
test "$CLAUDE_CODE_MAX_OUTPUT_TOKENS" = 4096 || exit 6
test "$(cat <&3)" = 'synthetic-credential' || exit 2
case "$*" in *synthetic-credential*) exit 3;; esac
case "$*" in *"--model probe-model --effort high --safe-mode --tools  "*"--max-turns 1 --system-prompt ` + ProbePrompt + `") ;; *) exit 4;; esac
test "$(cat)" = '` + ProbeInput + `' || exit 5
printf '%s' '` + body + `'
echo 'stderr line' >&2
exit ` + status + "\n"
}

func TestProbeRunsTheJudgmentLaunchAndReturnsItsOutput(t *testing.T) {
	d := testDriver(t, probeScript(`{"type":"result","is_error":false}`, "0"))
	out, err := d.Probe(t.Context(), "probe-model", "high", inference.Secret("synthetic-credential"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Version) != "2.1.267 (Claude Code)\n" || string(out.Stdout) != `{"type":"result","is_error":false}` ||
		string(out.Stderr) != "stderr line\n" || out.ExitStatus != 0 {
		t.Fatalf("output = %+v", out)
	}
}

func TestProbeReturnsARefusalAsOutput(t *testing.T) {
	refusal := `{"type":"result","is_error":true,"result":"version 2.1.251 or newer is required"}`
	d := testDriver(t, probeScript(refusal, "1"))
	out, err := d.Probe(t.Context(), "probe-model", "high", inference.Secret("synthetic-credential"))
	if err != nil {
		t.Fatal(err)
	}
	if out.ExitStatus != 1 || string(out.Stdout) != refusal {
		t.Fatalf("output = %+v", out)
	}
}

func TestProbeRefusesWhatItCannotRun(t *testing.T) {
	d := testDriver(t, probeScript(`{}`, "0"))
	for name, call := range map[string]func() error{
		"no model": func() error {
			_, err := d.Probe(t.Context(), "", "high", inference.Secret("synthetic-credential"))
			return err
		},
		"option-shaped model": func() error {
			_, err := d.Probe(t.Context(), "--debug", "high", inference.Secret("synthetic-credential"))
			return err
		},
		"spaced effort": func() error {
			_, err := d.Probe(t.Context(), "probe-model", "high low", inference.Secret("synthetic-credential"))
			return err
		},
		"no credential": func() error {
			_, err := d.Probe(t.Context(), "probe-model", "high", inference.Secret(""))
			return err
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s: probe ran", name)
		}
	}

	failingVersion := testDriver(t, "exit 1\n")
	if _, err := failingVersion.Probe(t.Context(), "probe-model", "high", inference.Secret("synthetic-credential")); err == nil ||
		!strings.Contains(err.Error(), "--version") {
		t.Fatalf("failed --version: err = %v", err)
	}

	execfixture.Write(t, d.config.Binary, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	if _, err := d.Probe(t.Context(), "probe-model", "high", inference.Secret("synthetic-credential")); err == nil {
		t.Fatal("probe ran a changed CLI")
	}
}

func TestProbeBoundsItsOutput(t *testing.T) {
	d := testDriver(t, `if [ "$1" = --version ]; then echo v; exit 0; fi
head -c 70000 /dev/zero
`)
	if _, err := d.Probe(t.Context(), "probe-model", "", inference.Secret("synthetic-credential")); err == nil {
		t.Fatal("probe accepted output past its bound")
	}
}

func TestProbeRefusesABusyDriver(t *testing.T) {
	d := testDriver(t, probeScript(`{}`, "0"))
	call, err := d.acquire(t.Context(), inference.ClassifierSiteID, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer d.release(call)
	if _, err := d.Probe(t.Context(), "probe-model", "high", inference.Secret("synthetic-credential")); err == nil ||
		!strings.Contains(err.Error(), "busy") {
		t.Fatalf("probe on a busy driver: err = %v", err)
	}
}

func TestDecodeProbeRunsTheJudgmentCompletionDecoder(t *testing.T) {
	t.Parallel()
	completion := func(turns, model string) []byte {
		return []byte(`{"type":"result","subtype":"success","is_error":false,"num_turns":` + turns +
			`,"stop_reason":"end_turn","result":"Sure: {\"answer\":\"OK\"}","permission_denials":[],` +
			`"usage":{"output_tokens":7,"server_tool_use":{"web_search_requests":0}},` +
			`"modelUsage":{"` + model + `":{"outputTokens":7,"webSearchRequests":0}}}`)
	}
	if err := DecodeProbe(completion("1", "probe-model"), "probe-model"); err != nil {
		t.Fatalf("a well-formed completion failed: %v", err)
	}
	for name, tc := range map[string]struct {
		stdout []byte
		cause  inference.DriverFailureCause
	}{
		"two turns":     {completion("2", "probe-model"), inference.DriverCauseCompletionTurns},
		"another model": {completion("1", "other-model"), inference.DriverCauseCompletionModelMismatch},
		"word answer": {
			[]byte(strings.Replace(string(completion("1", "probe-model")), `Sure: {\"answer\":\"OK\"}`, "OK", 1)),
			inference.DriverCauseAnswerNotFound,
		},
	} {
		if err := DecodeProbe(tc.stdout, "probe-model"); err == nil || !strings.Contains(err.Error(), string(tc.cause)) {
			t.Errorf("%s: err = %v; want cause %s", name, err, tc.cause)
		}
	}
}
