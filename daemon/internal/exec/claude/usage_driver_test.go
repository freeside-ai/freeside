package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/nodetest"
)

const fakeCLIStdout = `{"type":"control_response","response":{"subtype":"success","request_id":"usage-init","response":{}}}
{"type":"system","subtype":"init","note":"café ☕"}
{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}
{"type":"result","subtype":"success","is_error":false}
{"type":"control_response","response":{"subtype":"success","request_id":"usage-read","response":{"rate_limits":{}}}}
`

type usageDriverRun struct {
	stdout   string
	stdin    []map[string]any
	exitCode int
	elapsed  time.Duration
}

func runUsageDriver(t *testing.T, mode, prompt string, shorten ...string) usageDriverRun {
	t.Helper()
	node := nodetest.Path(t)
	production := map[string]string{
		"ANSWER_TIMEOUT_MS": "15000",
		"INIT_TIMEOUT_MS":   "120000",
		"EXIT_GRACE_MS":     "2000",
	}
	script := usageDriverScript
	for name, value := range production {
		if old := "const " + name + " = " + value + ";"; strings.Count(script, old) != 1 {
			t.Fatalf("driver constant %q moved", old)
		}
	}
	for _, name := range shorten {
		value, ok := production[name]
		if !ok {
			t.Fatalf("no driver timeout %q to shorten", name)
		}
		script = strings.Replace(script, "const "+name+" = "+value+";", "const "+name+" = 300;", 1)
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "usage-driver.cjs")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	fake, err := filepath.Abs("testdata/usage_driver_fake_cli.cjs")
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "stdin.jsonl")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := osexec.CommandContext(ctx, node, scriptPath, node, fake, mode, record) //nolint:gosec // fixed test fixtures
	command.Stdin = strings.NewReader(prompt)
	var stdout bytes.Buffer
	command.Stdout = &stdout
	started := time.Now()
	err = command.Run()
	run := usageDriverRun{stdout: stdout.String(), elapsed: time.Since(started)}
	if ctx.Err() != nil {
		t.Fatal("driver did not exit: the CLI's stdin was never closed")
	}
	var exitErr *osexec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		run.exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("run driver: %v", err)
	}
	recorded, err := os.ReadFile(record) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(recorded), "\n"), "\n") {
		var message map[string]any
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatalf("CLI stdin line %q: %v", line, err)
		}
		run.stdin = append(run.stdin, message)
	}
	return run
}

func stdinKinds(stdin []map[string]any) []string {
	kinds := make([]string, 0, len(stdin))
	for _, message := range stdin {
		kind, _ := message["type"].(string)
		if request, ok := message["request"].(map[string]any); ok {
			subtype, _ := request["subtype"].(string)
			id, _ := message["request_id"].(string)
			kind = subtype + ":" + id
		}
		kinds = append(kinds, kind)
	}
	return kinds
}

func TestUsageDriverRunsOneTurnAndOneUsageRead(t *testing.T) {
	t.Parallel()
	prompt := "Fix the bug.\n\nIt's in \"main.go\" — line 2.\n"
	for _, tc := range []struct {
		mode     string
		exitCode int
	}{{"answer", 0}, {"fail", 2}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			run := runUsageDriver(t, tc.mode, prompt)
			if run.stdout != fakeCLIStdout {
				t.Errorf("stdout differs from the CLI's:\n got %q\nwant %q", run.stdout, fakeCLIStdout)
			}
			if run.exitCode != tc.exitCode {
				t.Errorf("exit code = %d, want the CLI's %d", run.exitCode, tc.exitCode)
			}
			if got, want := strings.Join(stdinKinds(run.stdin), ","), "initialize:usage-init,user,get_usage:usage-read"; got != want {
				t.Fatalf("CLI stdin = %s, want %s", got, want)
			}
			user := run.stdin[1]["message"].(map[string]any) //nolint:forcetypeassert // shape checked above
			if user["role"] != "user" || user["content"] != prompt {
				t.Errorf("user message = %v, want the prompt verbatim", user)
			}
			if run.elapsed > 15*time.Second {
				t.Errorf("driver took %s: it waited past the usage answer", run.elapsed)
			}
		})
	}
}

func TestUsageDriverClosesStdinWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	run := runUsageDriver(t, "silent", "prompt", "ANSWER_TIMEOUT_MS")
	if run.exitCode != 0 {
		t.Errorf("exit code = %d, want 0", run.exitCode)
	}
	if got, want := strings.Join(stdinKinds(run.stdin), ","), "initialize:usage-init,user,get_usage:usage-read"; got != want {
		t.Errorf("CLI stdin = %s, want %s", got, want)
	}
	if want := strings.TrimSuffix(fakeCLIStdout, `{"type":"control_response","response":{"subtype":"success","request_id":"usage-read","response":{"rate_limits":{}}}}`+"\n"); run.stdout != want {
		t.Errorf("stdout = %q, want %q", run.stdout, want)
	}
}

func TestUsageDriverKeepsAnEarlyExit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode     string
		exitCode int
	}{{"early", 3}, {"signal", 128 + 15}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			run := runUsageDriver(t, tc.mode, "prompt")
			if run.exitCode != tc.exitCode {
				t.Errorf("exit code = %d, want %d", run.exitCode, tc.exitCode)
			}
			for _, kind := range stdinKinds(run.stdin) {
				if strings.HasPrefix(kind, "get_usage") {
					t.Errorf("CLI read %s after exiting before a result", kind)
				}
			}
		})
	}
}

func TestUsageDriverClosesStdinWithoutAnInitAnswer(t *testing.T) {
	t.Parallel()
	run := runUsageDriver(t, "mute", "prompt", "INIT_TIMEOUT_MS")
	if run.exitCode != 0 {
		t.Errorf("exit code = %d, want the CLI's 0", run.exitCode)
	}
	if got, want := strings.Join(stdinKinds(run.stdin), ","), "initialize:usage-init"; got != want {
		t.Errorf("CLI stdin = %s, want %s", got, want)
	}
	if run.elapsed > 15*time.Second {
		t.Errorf("driver took %s", run.elapsed)
	}
}

func TestUsageDriverDoesNotWaitForAPipeHolder(t *testing.T) {
	t.Parallel()
	run := runUsageDriver(t, "linger", "prompt", "EXIT_GRACE_MS")
	if run.exitCode != 4 {
		t.Errorf("exit code = %d, want the CLI's 4", run.exitCode)
	}
	if run.elapsed > 15*time.Second {
		t.Errorf("driver took %s: it waited for the descendant holding stdout", run.elapsed)
	}
}
