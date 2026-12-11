package daemoncompose

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareWardScratchSweepsCrashLeftoverUnderStateDir(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	wantParent := filepath.Join(stateDir, wardScratchDirName)
	leftover := filepath.Join(wantParent, "freeside-handoff-run-crash-seed-999")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "staged.txt"), []byte("crash\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := prepareWardScratch(stateDir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("prepareWardScratch: %v", err)
	}
	if !filepath.IsAbs(got) || got != wantParent {
		t.Fatalf("prepareWardScratch returned %q, want absolute %q", got, wantParent)
	}
	if _, err := os.Lstat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("crash leftover %s still exists (err=%v)", leftover, err)
	}
}
