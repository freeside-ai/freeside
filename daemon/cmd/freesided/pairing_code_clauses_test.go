package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPairingCodeThroughAStateDirAliasNamesTheCanonicalDirectory(t *testing.T) {
	t.Parallel()
	p, calls := startPairingControlTest(t, nil)
	alias := filepath.Join(t.TempDir(), "state-alias")
	if err := os.Symlink(p.stateDir, alias); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := runPairingCodeCommand(t.Context(), []string{"-state-dir", alias}, &stdout, io.Discard); err != nil {
		t.Fatalf("pairing code through a state directory alias: %v", err)
	}
	if calls.Load() != 1 || !strings.Contains(stdout.String(), "TESTCODE") {
		t.Fatalf("alias minted %d codes with output %q, want one TESTCODE", calls.Load(), stdout.String())
	}
}
