//go:build darwin && cgo

package cordon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const retainedClaudeStandIn = `#!/bin/sh
if [ "$1" = helper ]; then echo helper; exit 0; fi
cat "$0" >/dev/null || exit 3
"$0" helper || exit 4
echo approved
`

func TestCordonRunsTheRetainedClaudeByNameAndNothingBesideIt(t *testing.T) {
	t.Parallel()
	requireNestedSandbox(t)
	defaultState := filepath.Join("Library", "Application Support", "Freeside")
	for name, layout := range map[string]struct {
		stateUnder string
		bundled    bool
	}{
		"default state directory":    {stateUnder: defaultState},
		"state under home .freeside": {stateUnder: filepath.Join(".freeside", "daemon")},
		"bundled build":              {stateUnder: defaultState, bundled: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(root, "home")
			state := filepath.Join(home, layout.stateUnder)
			account := Account{Home: home, UserTemp: filepath.Join(root, "user", "T"), UserCache: filepath.Join(root, "user", "C")}
			source := filepath.Join(home, ".local", "share", "claude", "versions", "1")
			if layout.bundled {
				source = filepath.Join(filepath.Dir(source), "bundles", "1@a", "claude.app", "Contents", "MacOS", claudeName)
				for _, name := range claudeBundleCompanions {
					companion := filepath.Join(source, "..", "..", name)
					if err := os.MkdirAll(filepath.Dir(companion), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(companion, []byte("sealed"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, dir := range []string{state, filepath.Dir(source), account.UserTemp, account.UserCache} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			execfixture.Write(t, source, []byte(retainedClaudeStandIn), 0o700)
			digest, err := fileSHA256(source)
			if err != nil {
				t.Fatal(err)
			}
			vendorLink := ClaudePinSource(home).Link
			if err := os.MkdirAll(filepath.Dir(vendorLink), 0o700); err != nil {
				t.Fatal(err)
			}
			execfixture.Write(t, vendorLink, []byte("#!/bin/sh\necho unapproved\nexit 1\n"), 0o700)
			cfg, err := NewDaemonConfig(BackendConfig{
				AgentCLI: source, AgentCLISHA256: digest, Projects: home,
				StallLimit: DefaultStallLimit, EndGrace: DefaultEndGrace, EndProofTimeout: DefaultEndProofTimeout,
			}, account, state, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			cfg.agentSigned = func(string) error { return nil }
			if err := (&Backend{cfg: cfg}).pinRefusal(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
			neighbor := filepath.Join(filepath.Dir(cfg.AgentCLI), ".claude-staging")
			if err := os.WriteFile(neighbor, []byte("private"), 0o600); err != nil {
				t.Fatal(err)
			}
			if app, bundled := claudeBundle(cfg.AgentCLI); bundled != layout.bundled {
				t.Fatalf("retained %q as bundled=%v", cfg.AgentCLI, bundled)
			} else if bundled {
				neighbor = filepath.Join(app, "Contents", "Info.plist")
			}
			dir := t.TempDir()
			rules := filepath.Join(dir, "rules.sb")
			if err := os.WriteFile(rules, cordonedRules(t, cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"-f", rules}, sandboxParams(cfg, dir, filepath.Join(dir, "given"), filepath.Join(dir, "tag"))...)
			args = append(args, "/bin/sh", "-c",
				`[ "$(command -v claude)" = "$1" ] || exit 5
claude || exit $?
! cat "$2" 2>/dev/null || exit 6
! ls "$(dirname "$1")" >/dev/null 2>&1 || exit 7
! (echo changed > "$1") 2>/dev/null || exit 8`,
				"check", cfg.AgentCLI, neighbor)
			cmd := exec.Command(sandboxExec, args...) //nolint:gosec // G204: fixed sandbox probe with test-owned paths
			cmd.Env = []string{"HOME=" + home, "PATH=" + strings.Join(cfg.Path, ":")}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != "helper\napproved\n" {
				t.Fatalf("the retained Claude under the cordon: %v: %q", err, out)
			}
		})
	}
}

func TestARestartedCordonLaunchesTheRetainedClaudeOnceItsSourceIsGone(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	approved, err := os.ReadFile(f.cfg.AgentCLI)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(f.cfg.Home, ".local", "share", "claude", "versions", "1")
	if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, source, approved, 0o700)
	f.cfg.agentSource = source
	f.cfg.AgentCLI = retainedClaudePath(filepath.Dir(f.cfg.RunsRoot), f.cfg.AgentCLISHA256, false)
	f.cfg.Path = append([]string{filepath.Dir(f.cfg.AgentCLI)}, f.cfg.Path...)
	launch := func(runID string) {
		t.Helper()
		got, err := f.backend(t).Launch(t.Context(), hostRequest(runID, "", "exit", "0", "approved", "bytes"))
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		transcript, err := os.ReadFile(got.TranscriptPath)
		if err != nil {
			t.Fatal(err)
		}
		if got.ExitCode != 0 || strings.TrimSpace(string(transcript)) != "approved bytes" {
			t.Fatalf("launch %s ended %d: %q", runID, got.ExitCode, transcript)
		}
	}
	launch("before")
	unapproved := []byte("#!/bin/sh\necho unapproved\n")
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, source, unapproved, 0o700)
	link := ClaudePinSource(f.cfg.Home).Link
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, link, unapproved, 0o700)
	launch("after")
}
