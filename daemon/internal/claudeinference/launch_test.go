package claudeinference

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

const launchToken inference.Secret = "synthetic-credential"

func launchScript(arguments, stdin, body, status string) string {
	return `if [ "$1" = --version ]; then
  test -z "$CLAUDE_CODE_OAUTH_TOKEN$CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" || exit 9
  (: <&3) 2>/dev/null && exit 9
  echo '2.1.267 (Claude Code)'
  exit 0
fi
test "$CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR" = 3 || exit 2
test "$(cat <&3)" = 'synthetic-credential' || exit 2
env | grep -q synthetic-credential && exit 3
case "$*" in *synthetic-credential*) exit 3;; esac
test -z "$ANTHROPIC_API_KEY$ANTHROPIC_BASE_URL" || exit 3
test "$HOME" -ef "$PWD" && test "$CLAUDE_CONFIG_DIR" -ef "$PWD" || exit 4
test "$(stat -c %a . 2>/dev/null || stat -f %Lp .)" = 700 || exit 4
test "$*" = '` + arguments + `' || exit 5
test "$(cat)" = '` + stdin + `' || exit 6
printf '%s' '` + body + `'
echo 'stderr line' >&2
exit ` + status + "\n"
}

func TestHostLaunchesKeepTheTokenOnItsDescriptor(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "ambient-key")
	const containment = `--safe-mode --tools  --strict-mcp-config --mcp-config {"mcpServers":{}} --no-session-persistence --max-turns 1`
	for name, tc := range map[string]struct {
		arguments, stdin string
		run              func(*Driver) (ProbeOutput, error)
	}{
		"credential probe": {
			arguments: "-p --output-format json " + containment + " --system-prompt " + ProbePrompt,
			stdin:     ProbeInput,
			run:       func(d *Driver) (ProbeOutput, error) { return d.ProbeCredential(t.Context(), launchToken) },
		},
		"initialize": {
			arguments: "-p --input-format stream-json --output-format stream-json --verbose " + containment,
			stdin:     `{"type":"control_request","request_id":"freeside-model-discovery","request":{"subtype":"initialize"}}`,
			run:       func(d *Driver) (ProbeOutput, error) { return d.Initialize(t.Context(), launchToken) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := tc.run(testDriver(t, launchScript(tc.arguments, tc.stdin, `{"type":"result"}`, "1")))
			if err != nil {
				t.Fatal(err)
			}
			if string(out.Version) != "2.1.267 (Claude Code)\n" || string(out.Stdout) != `{"type":"result"}` ||
				string(out.Stderr) != "stderr line\n" || out.ExitStatus != 1 {
				t.Fatalf("output = %+v", out)
			}
		})
	}
}

func TestHostLaunchesKeepAClaudeBundle(t *testing.T) {
	contents := filepath.Join(t.TempDir(), "claude.app", "Contents")
	for _, name := range []string{"Info.plist", filepath.Join("_CodeSignature", "CodeResources")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(contents, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(contents, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	executable := filepath.Join(contents, "MacOS", "claude")
	if err := os.Mkdir(filepath.Dir(executable), 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte(`#!/bin/sh
contents="${0%/*}/.."
test "$(cat "$contents/Info.plist")" = Info.plist || exit 1
test "$(cat "$contents/_CodeSignature/CodeResources")" = _CodeSignature/CodeResources || exit 1
echo '2.1.347 (Claude Code)'
`)
	execfixture.Write(t, executable, body, 0o700)
	link := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink(executable, link); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)
	for name, binary := range map[string]string{"direct": executable, "linked": link} {
		t.Run(name, func(t *testing.T) {
			d, err := New(Config{Binary: binary, SHA256: hex.EncodeToString(digest[:])})
			if err != nil {
				t.Fatal(err)
			}
			out, err := d.Initialize(t.Context(), launchToken)
			if err != nil || out.ExitStatus != 0 {
				t.Fatalf("initialize = %+v, %v", out, err)
			}
		})
	}
}

func TestHostLaunchErrorsNameTheFailureWithoutItsOutput(t *testing.T) {
	const echo = `if [ "$1" = --version ]; then echo v; exit 0; fi
cat <&3
cat <&3 >&2
`
	for name, tc := range map[string]struct {
		script string
		token  inference.Secret
		run    func(*Driver, inference.Secret) (ProbeOutput, error)
		want   string
	}{
		"no credential": {
			script: echo, run: probeCredentialWith(t), want: "claude credential probe: needs a credential",
		},
		"no discovery credential": {
			script: echo, run: initializeWith(t), want: "claude model discovery: needs a credential",
		},
		"failed version": {
			script: "cat <&3 >&2\nexit 1\n", token: launchToken,
			run: probeCredentialWith(t), want: "claude credential probe: --version failed",
		},
		"probe past 64 KiB": {
			script: echo + "head -c 70000 /dev/zero\n", token: launchToken,
			run: probeCredentialWith(t), want: "claude credential probe: call timed out or overflowed its output bound",
		},
		"discovery past 1 MiB": {
			script: echo + "head -c 1100000 /dev/zero\n", token: launchToken,
			run: initializeWith(t), want: "claude model discovery: call timed out or overflowed its output bound",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := tc.run(testDriver(t, tc.script), tc.token)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(out.Stdout)+len(out.Stderr)+len(out.Version) != 0 {
				t.Fatalf("a failed launch returned output %+v", out)
			}
		})
	}
}

func TestInitializeAllowsAReportLargerThanAProbeAnswer(t *testing.T) {
	d := testDriver(t, `if [ "$1" = --version ]; then echo v; exit 0; fi
head -c 70000 /dev/zero
`)
	out, err := d.Initialize(t.Context(), launchToken)
	if err != nil || len(out.Stdout) != 70000 {
		t.Fatalf("initialize = %d bytes, %v", len(out.Stdout), err)
	}
}

func TestDiscoveryRefusesANamedPipeBeforeReadingTheCLI(t *testing.T) {
	path := t.TempDir() + "/claude"
	if err := syscall.Mkfifo(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Binary: path, SHA256: strings.Repeat("a", 64)}); err == nil || !strings.Contains(err.Error(), "invalid Claude inference executable") {
		t.Fatalf("discovery accepted an invalid executable: %v", err)
	}
}

func TestHostLaunchesNeverRunAChangedCLI(t *testing.T) {
	d := testDriver(t, "exit 0\n")
	marker := t.TempDir() + "/ran"
	execfixture.Write(t, d.config.Binary, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700)
	for name, run := range map[string]func(*Driver, inference.Secret) (ProbeOutput, error){
		"credential probe": probeCredentialWith(t), "initialize": initializeWith(t),
	} {
		if _, err := run(d, launchToken); err == nil || !strings.Contains(err.Error(), "pin changed") {
			t.Errorf("%s with a changed CLI = %v", name, err)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the changed CLI ran: %v", err)
	}
}

func probeCredentialWith(t *testing.T) func(*Driver, inference.Secret) (ProbeOutput, error) {
	return func(d *Driver, token inference.Secret) (ProbeOutput, error) {
		return d.ProbeCredential(t.Context(), token)
	}
}

func initializeWith(t *testing.T) func(*Driver, inference.Secret) (ProbeOutput, error) {
	return func(d *Driver, token inference.Secret) (ProbeOutput, error) { return d.Initialize(t.Context(), token) }
}
