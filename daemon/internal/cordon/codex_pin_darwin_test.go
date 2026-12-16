//go:build darwin && cgo

package cordon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCordonCanExecuteOnlyTheRetainedPinInTheProtectedToolsDirectory(t *testing.T) {
	t.Parallel()
	requireNestedSandbox(t)
	cfg := newHostFixture(t).cfg
	cfg.codexSource = "/usr/bin/true"
	digest, err := fileSHA256(cfg.codexSource)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CodexCLISHA256 = digest
	cfg.CodexCLI = retainedCodexPath(filepath.Dir(cfg.RunsRoot), digest)
	if err := cfg.checkCodexPin(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules.sb")
	if err := os.WriteFile(rules, cordonedRules(t, cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	neighbor := filepath.Join(filepath.Dir(cfg.CodexCLI), "neighbor")
	if err := os.WriteFile(neighbor, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"-f", rules}, sandboxParams(cfg, dir, filepath.Join(dir, "given"), filepath.Join(dir, "tag"))...)
	args = append(args, "/bin/sh", "-c", `"$1" && ! cat "$2" && ! (echo changed > "$1")`, "check", cfg.CodexCLI, neighbor)
	if out, err := exec.Command(sandboxExec, args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed sandbox probe with test-owned paths
		t.Fatalf("protected Codex pin: %v: %s", err, out)
	}
}
