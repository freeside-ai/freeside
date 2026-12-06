package macverify

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyTreeReplacesAFileOrSymlinkWithoutWritingThroughIt(t *testing.T) {
	t.Parallel()
	src, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	writeWorkspaceFile(t, outside, "victim", "outside")
	writeWorkspaceFile(t, src, "a", "new a")
	writeWorkspaceFile(t, src, "link", "new link")
	writeWorkspaceFile(t, dst, "a", "old a")
	if err := os.Symlink(victim, filepath.Join(dst, "link")); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(src, dst, nil); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	for name, want := range map[string]string{"a": "new a", "link": "new link"} {
		info, err := os.Lstat(filepath.Join(dst, name))
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%s after the copy = %v, %v; want a regular file", name, info, err)
		}
		if got, _ := fs.ReadFile(os.DirFS(dst), name); string(got) != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got, _ := fs.ReadFile(os.DirFS(outside), "victim"); string(got) != "outside" {
		t.Fatalf("the copy wrote through a symlink: victim = %q", got)
	}
}

func TestCopyTreeRefusesADirectoryTargetThatIsASymlink(t *testing.T) {
	t.Parallel()
	src, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
	writeWorkspaceFile(t, src, "dir/file", "content")
	if err := os.Symlink(outside, filepath.Join(dst, "dir")); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(src, dst, nil); err == nil {
		t.Fatal("copyTree followed a symlinked directory target")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("the copy wrote through a symlinked directory: %v", entries)
	}
}
