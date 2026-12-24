package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
)

func gitForAdoptTest(t *testing.T, dir string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: fixed test arguments
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestFixtureGitIgnoresAmbientGitDir(t *testing.T) {
	decoy := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	gitForAdoptTest(t, decoy, nil, "init", "-q")
	fixture := t.TempDir()
	gitForAdoptTest(t, fixture, nil, "init", "-q")
	gitForAdoptTest(t, fixture, nil, "config", "freeside.fixture", "target")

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
}
