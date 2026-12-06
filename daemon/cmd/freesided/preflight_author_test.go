package main

import (
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
)

func authorPreflightRepository(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	root := t.TempDir()
	authorPreflightGit(t, root, "init", "-q")
	authorPreflightGit(t, root, "config", "user.name", "Test")
	authorPreflightGit(t, root, "config", "user.email", "test@example.invalid")
	for path, body := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	authorPreflightGit(t, root, "add", ".")
	authorPreflightGit(t, root, "commit", "-qm", "fixture")
	return root, authorPreflightGit(t, root, "rev-parse", "HEAD")
}

func authorPreflightGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	return authorPreflightGitInput(t, root, nil, args...)
}

func authorPreflightGitInput(t *testing.T, root string, stdin io.Reader, args ...string) string {
	t.Helper()
	command := osexec.Command("git", append([]string{"-C", root}, args...)...) //nolint:gosec // Test-owned fixture directory and fixed Git arguments.
	command.Stdin = stdin
	command.Env = gitenv.Scrubbed()
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func TestFixtureGitIgnoresAmbientGitDir(t *testing.T) {
	for _, tc := range []struct {
		name string
		git  func(t *testing.T, root string, args ...string)
	}{
		{"gitForAdoptTest", func(t *testing.T, root string, args ...string) {
			t.Helper()
			gitForAdoptTest(t, root, nil, args...)
		}},
		{"authorPreflightGit", func(t *testing.T, root string, args ...string) {
			t.Helper()
			authorPreflightGit(t, root, args...)
		}},
		{"authorPreflightGitInput", func(t *testing.T, root string, args ...string) {
			t.Helper()
			authorPreflightGitInput(t, root, strings.NewReader(""), args...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoy := t.TempDir()
			t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
			tc.git(t, decoy, "init", "-q")
			fixture := t.TempDir()
			tc.git(t, fixture, "init", "-q")
			tc.git(t, fixture, "config", "freeside.fixture", "target")

			fixtureConfig, err := os.ReadFile(filepath.Join(fixture, ".git", "config")) //nolint:gosec // G304: fixed config path under a test-owned temp repository
			if err != nil {
				t.Errorf("fixture command did not create its target repository: %v", err)
			} else if !strings.Contains(string(fixtureConfig), "fixture = target") {
				t.Error("fixture command did not update its target repository")
			}
			decoyConfig, err := os.ReadFile(filepath.Join(decoy, ".git", "config")) //nolint:gosec // G304: fixed config path under a test-owned temp repository
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(decoyConfig), "fixture = target") {
				t.Error("fixture command inherited the ambient GIT_DIR and updated the decoy repository")
			}
		})
	}
}

func TestPreflightAuthorInputBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		files      map[string]string
		wantReason string
	}{
		{"template exceeds its limit", map[string]string{".github/PULL_REQUEST_TEMPLATE.md": strings.Repeat("t", (64<<10)+1)}, "pr_template: 65537 bytes (limit 65536)"},
		{"composed instructions exceed their limit", map[string]string{"AGENTS.md": strings.Repeat("a", 256<<10)}, "instruction_snapshot:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base := authorPreflightRepository(t, tc.files)
			err := checkPreflightAuthorInputs(t.Context(), preflightConfig{RepositoryCheckout: root, BaseSHA: base}, engine.ReviewHostInstructions{})
			if err == nil || !strings.Contains(err.Error(), tc.wantReason) {
				t.Fatalf("preflight refusal = %v, want %q", err, tc.wantReason)
			}
		})
	}
}
