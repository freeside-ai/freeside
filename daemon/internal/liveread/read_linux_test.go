//go:build linux

package liveread

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadRegularFileAndMissing(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(regular, []byte("abcdefgh"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		path   string
		offset int64
		limit  int
		want   string
	}{
		{"offset-under-cap", regular, 2, 3, "cde"},
		{"offset-to-end", regular, 6, 100, "gh"},
		{"offset-past-end", regular, 100, 10, ""},
		{"missing-file", filepath.Join(dir, "absent.jsonl"), 0, 100, ""},
		{"missing-parent", filepath.Join(dir, "absent-dir", "transcript.jsonl"), 0, 100, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := Read(&out, tc.path, tc.offset, tc.limit); err != nil {
				t.Fatalf("Read(%q, %d, %d) = %v, want nil", tc.path, tc.offset, tc.limit, err)
			}
			if out.String() != tc.want {
				t.Errorf("Read(%q, %d, %d) = %q, want %q", tc.path, tc.offset, tc.limit, out.String(), tc.want)
			}
		})
	}
}

func TestReadRefusesLinksAndNonRegularFiles(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(realDir, "transcript.jsonl")
	if err := os.WriteFile(regular, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	leafLink := filepath.Join(realDir, "leaf-link.jsonl")
	if err := os.Symlink(regular, leafLink); err != nil {
		t.Fatal(err)
	}
	parentLink := filepath.Join(dir, "parent-link")
	if err := os.Symlink(realDir, parentLink); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(realDir, "transcript.fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		path    string
		wantErr error
	}{
		{"last-component-link", leafLink, ErrSymlink},
		{"parent-directory-link", filepath.Join(parentLink, "transcript.jsonl"), ErrSymlink},
		{"fifo", fifo, ErrNotRegular},
		{"directory", realDir, ErrNotRegular},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := Read(&out, tc.path, 0, 1024)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Read(%q) = %v, want %v", tc.path, err, tc.wantErr)
			}
			if out.Len() != 0 {
				t.Errorf("Read(%q) wrote %q on refusal", tc.path, out.String())
			}
		})
	}
}
