package ward

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareScratchParentRemovesOnlyPrefixedEntriesIncludingReadOnlyTrees(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "ward-scratch")

	leftoverDir := filepath.Join(parent, "freeside-handoff-run-1-seed-123")
	readOnlySubdir := filepath.Join(leftoverDir, "pkg", "mod")
	if err := os.MkdirAll(readOnlySubdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readOnlySubdir, "cached.go"), []byte("package mod\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnlySubdir, 0o500); err != nil { //nolint:gosec // G302: read-only directory fixture like a Go module cache
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnlySubdir, 0o700) }) //nolint:gosec // G302: restore owner-only perms for temp-dir teardown

	leftoverFile := filepath.Join(parent, "freeside-ward-audit-run-1-9.tar")
	if err := os.WriteFile(leftoverFile, []byte("tar"), 0o600); err != nil {
		t.Fatal(err)
	}

	keepPath := filepath.Join(parent, "keep-me")
	if err := os.WriteFile(keepPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := PrepareScratchParent(parent, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("PrepareScratchParent: %v", err)
	}
	for _, removed := range []string{leftoverDir, leftoverFile} {
		if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("leftover %s still exists (err=%v)", removed, err)
		}
	}
	if _, err := os.Lstat(keepPath); err != nil {
		t.Errorf("non-prefixed entry %s was not kept: %v", keepPath, err)
	}
}

func TestPrepareScratchParentKeepsSymlinkedEntryAndLeavesTargetUntouched(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	parent := filepath.Join(base, "ward-scratch")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	outsideFile := filepath.Join(outside, "keep.txt")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "freeside-handoff-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	if err := PrepareScratchParent(parent, logger); err != nil {
		t.Fatalf("PrepareScratchParent: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink %s was not kept (info=%v err=%v)", link, info, err)
	}
	if _, err := os.Lstat(outsideFile); err != nil {
		t.Errorf("symlink target content %s was touched: %v", outsideFile, err)
	}
	if logs.Len() == 0 {
		t.Error("expected warning log for kept symlink entry")
	}
}

func TestPrepareScratchParentRefusesSymlinkOrRelativeParent(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "real-dir")
	targetChild := filepath.Join(target, "freeside-handoff-keep", "file.txt")
	if err := os.MkdirAll(filepath.Dir(targetChild), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetChild, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkParent := filepath.Join(base, "ward-scratch-link")
	if err := os.Symlink(target, symlinkParent); err != nil {
		t.Fatal(err)
	}

	if err := PrepareScratchParent(symlinkParent, nil); err == nil {
		t.Fatal("PrepareScratchParent on symlink parent = nil, want error")
	}
	if _, err := os.Lstat(targetChild); err != nil {
		t.Errorf("symlink parent target child %s was removed: %v", targetChild, err)
	}
	if err := PrepareScratchParent("relative/ward-scratch", nil); err == nil {
		t.Fatal("PrepareScratchParent on relative parent = nil, want error")
	}
}
