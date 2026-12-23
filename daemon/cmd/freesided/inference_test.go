package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
)

func judgmentFixture(t *testing.T) (daemoncompose.JudgmentConfig, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // G302: owner traversal is required for the private credential directory.
		t.Fatal(err)
	}
	bin := filepath.Join(root, "cli")
	b := []byte("#!/bin/sh\nexit 1\n")
	h := sha256.Sum256(b)
	if err := os.WriteFile(bin, b, 0o700); err != nil { //nolint:gosec // G306: executable fixture in an owner-only test directory.
		t.Fatal(err)
	}
	return daemoncompose.JudgmentConfig{CLI: claudeinference.Config{Binary: bin, SHA256: hex.EncodeToString(h[:])}}, root
}

func TestJudgmentFlagsRefuseTheRemovedAuthSnapshotAndModelFlags(t *testing.T) {
	t.Parallel()
	cfg, _ := judgmentFixture(t)
	args := []string{"-judgment-claude-bin", cfg.CLI.Binary, "-judgment-claude-sha256", cfg.CLI.SHA256}
	parse := func(args []string) (daemoncompose.JudgmentConfig, error) {
		var parsed daemoncompose.JudgmentConfig
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		judgmentFlags(flags, &parsed)
		return parsed, flags.Parse(args)
	}
	parsed, err := parse(args)
	if err != nil {
		t.Fatal(err)
	}
	if parsed != cfg {
		t.Fatal("flag binding mismatch")
	}
	if _, _, err := daemoncompose.ComposeJudgments(parsed); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"-judgment-auth-snapshot", "-judgment-model"} {
		if _, err := parse(append(slices.Clone(args), removed, "value")); err == nil ||
			!strings.Contains(err.Error(), "flag provided but not defined") {
			t.Fatalf("removed flag %s: err = %v, want it unknown", removed, err)
		}
	}
}
