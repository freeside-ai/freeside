package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseVerificationMemoryNeedsADaemon(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	err := runReleaseVerificationMemoryCommand(t.Context(), []string{"-db", dbPath, "-task", "task-1"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no daemon is running") {
		t.Fatalf("release with no daemon = %v, want a refusal", err)
	}
}

func TestReleaseVerificationMemoryFlags(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"-task", "task-1"},
		{"-db", "freeside.db"},
		{"-db", "freeside.db", "-task", "task-1", "extra"},
	} {
		if _, err := parseReleaseVerificationMemoryConfig(args, io.Discard); err == nil {
			t.Errorf("%v parsed, want a refusal", args)
		}
	}
}
