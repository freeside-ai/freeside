package ward

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNewVerificationCIDPathCleanupRemovesTheCIDFileButKeepsADirectoryTheCLIFilled(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	path, cleanup, err := newVerificationCIDPath()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != base || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("cidfile directory %s mode %s, want a fresh 0700 directory under %s", dir, info.Mode(), base)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cidfile exists before the CLI writes it: %v", err)
	}
	extra := filepath.Join(dir, "extra")
	for _, p := range []string{path, extra} {
		if err := os.WriteFile(p, []byte("abc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cleanup()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup left the cidfile: %v", err)
	}
	if _, err := os.Lstat(extra); err != nil {
		t.Fatalf("cleanup removed a directory holding another entry: %v", err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup left an emptied directory: %v", err)
	}
}

func TestRefuseExistingCIDFileRefusesEvenADanglingSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	if err := refuseExistingCIDFile(missing); err != nil {
		t.Fatalf("a missing path was refused: %v", err)
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := refuseExistingCIDFile(dangling); err == nil {
		t.Fatal("a dangling symlink was accepted")
	}
	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseExistingCIDFile(regular); err == nil {
		t.Fatal("an existing file was accepted")
	}
}

func TestReadVerificationContainerIDKeepsNotExistOnlyForAMissingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := readVerificationContainerID(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing cidfile error = %v, want os.ErrNotExist in its chain", err)
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, err := readVerificationContainerID(dangling); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dangling symlink error = %v, want an identity error without os.ErrNotExist", err)
	}
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, err := readVerificationContainerID(target); err != nil || id != "abc" {
		t.Fatalf("readVerificationContainerID = %q, %v, want abc", id, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if id, err := readVerificationContainerID(link); err == nil {
		t.Fatalf("a symlink to a valid cidfile was followed and read %q", id)
	}
	if _, err := readVerificationContainerID(dir); err == nil {
		t.Fatal("a directory was read as an identity")
	}
}
