package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestRetainingCodexRefusesOversizedInputBeforeStaging(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	execfixture.Write(t, source, nil, 0o700)
	if err := os.Truncate(source, maxCLISize+1); err != nil {
		t.Fatal(err)
	}
	cfg := Config{CodexCLI: retainedCodexPath(root, strings.Repeat("a", 64))}
	if err := cfg.retainCodex(source); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("retaining oversized Codex = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(cfg.CodexCLI)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized Codex reached staging: %v", err)
	}
}

func TestCodexPinSurvivesPackageRemovalAndRejectsUnapprovedRecovery(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	source := filepath.Join(root, "original")
	approved := []byte("#!/bin/sh\nexit 0\n")
	execfixture.Write(t, source, approved, 0o700)
	agent := filepath.Join(root, "claude")
	execfixture.Write(t, agent, approved, 0o700)
	pin, err := fileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "Application Support")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	configure := func() Config {
		t.Helper()
		cfg, err := NewConfig(BackendConfig{
			AgentCLI: agent, AgentCLISHA256: pin, Projects: root, CodexCLI: source, CodexCLISHA256: pin,
			StallLimit: DefaultStallLimit, EndGrace: DefaultEndGrace, EndProofTimeout: DefaultEndProofTimeout,
		}, Account{Home: root, UserTemp: root, UserCache: root}, state, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.validate(); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := configure()
	check := func(c Config) {
		t.Helper()
		if err := (&Backend{cfg: c}).pinRefusal(); err != nil {
			t.Fatal(err)
		}
		if got, err := fileSHA256(c.CodexCLI); err != nil || got != pin {
			t.Fatalf("retained digest = %q, %v", got, err)
		}
		if info, err := os.Stat(c.CodexCLI); err != nil || info.Mode().Perm() != 0o500 {
			t.Fatalf("retained executable = %v, %v", info, err)
		}
	}
	check(cfg)
	if err := os.Rename(source, filepath.Join(root, "removed")); err != nil {
		t.Fatal(err)
	}
	check(cfg)
	check(configure())
	if err := os.Chmod(cfg.CodexCLI, 0o600); err != nil {
		t.Fatal(err)
	}
	check(cfg)
	if err := os.Chmod(cfg.CodexCLI, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.CodexCLI, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(root, "codex")
	execfixture.Write(t, fallback, []byte("unapproved replacement"), 0o700)
	if err := cfg.checkCodexPin(); err == nil || !strings.Contains(err.Error(), pin) {
		t.Fatalf("unapproved replacement error = %v", err)
	}
	backend := Backend{cfg: cfg}
	if err := backend.askBeforeJob(t.Context(), false); err == nil || !strings.Contains(err.Error(), pin) {
		t.Fatalf("attended probe accepted an unapproved replacement: %v", err)
	}
	execfixture.Write(t, fallback, approved, 0o700)
	check(configure())
	if !strings.Contains(string(cordonedRules(t, cfg)), "(allow file-read-data file-read-xattr (literal "+sbString(cfg.CodexCLI)+"))") {
		t.Fatal("the retained executable is unreadable under the cordon")
	}
}
