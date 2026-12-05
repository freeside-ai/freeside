package nodetest

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestRunsNamesABrokenNodeAndPassesAWorkingOne(t *testing.T) {
	t.Parallel()
	broken := filepath.Join(t.TempDir(), "node")
	working := filepath.Join(t.TempDir(), "node")
	execfixture.Write(t, broken, []byte("#!/bin/sh\necho 'mise ERROR No version is set for shim: node' >&2\nexit 1\n"), 0o700)
	execfixture.Write(t, working, []byte("#!/bin/sh\necho v22.0.0\nexit 0\n"), 0o700)

	err := runs(t.Context(), broken)
	if err == nil {
		t.Fatal("broken node: runs returned nil")
	}
	for _, want := range []string{broken, "No version is set for shim: node"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("broken node: error %q does not contain %q", err, want)
		}
	}
	if err := runs(t.Context(), working); err != nil {
		t.Errorf("working node: %v", err)
	}
}
