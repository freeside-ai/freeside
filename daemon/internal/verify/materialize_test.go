package verify

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeWritesHeadTree(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{
		testRecipePath: trustedRecipeBytes,
		"README.md":    "base readme",
		"pkg/lib.go":   "package pkg\n",
	})
	head := commitCandidate(t, dir, base, map[string]string{
		"README.md":  "candidate readme",
		"pkg/new.go": "package pkg // new\n",
		"pkg/lib.go": "",
	})
	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "workspace")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	for path, want := range map[string]string{
		"README.md":    "candidate readme",
		"pkg/new.go":   "package pkg // new\n",
		testRecipePath: trustedRecipeBytes,
	} {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(path))) //nolint:gosec // G304: test-owned workspace
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "pkg", "lib.go")); !errors.Is(err, os.ErrNotExist) {
		t.Error("deleted pkg/lib.go materialized anyway")
	}
	if _, err := os.Stat(filepath.Join(dest, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Error("workspace carries a .git directory")
	}
}

func TestMaterializeMismatchedHeadFailsClosed(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"README.md": "base"})
	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "workspace")
	err := g.materialize(context.Background(), "0123456789abcdef0123456789abcdef01234567", dest)
	if !errors.Is(err, ErrHeadMismatch) {
		t.Fatalf("err = %v, want ErrHeadMismatch", err)
	}
	if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
		t.Error("workspace was created despite the head mismatch")
	}
}

func TestMaterializeLeavesCheckoutUntouched(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"README.md": "base readme"})
	head := commitCandidate(t, dir, base, map[string]string{"README.md": "candidate readme"})
	g := newTestRunner(t, dir)
	if err := g.materialize(context.Background(), head, filepath.Join(t.TempDir(), "ws")); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if got := runGit(t, dir, "rev-parse", "HEAD"); got != base {
		t.Errorf("checkout HEAD moved to %s, want base %s", got, base)
	}
	got, err := os.ReadFile(filepath.Join(dir, "README.md")) //nolint:gosec // G304: test-owned fixture checkout
	if err != nil {
		t.Fatalf("read checkout README: %v", err)
	}
	if string(got) != "base readme" {
		t.Errorf("checkout worktree README = %q, want the base content", got)
	}
	if status := runGit(t, dir, "status", "--porcelain"); status != "" {
		t.Errorf("checkout status not clean after materialize:\n%s", status)
	}
}

func TestMaterializePreservesBytesUnderAttributes(t *testing.T) {
	t.Parallel()
	attrs := "id.txt ident\n*.txt text eol=crlf\n"
	idBlob := "$Id$\nhello\n"
	unixBlob := "a\nb\n"
	dir, base := initRepo(t, map[string]string{
		".gitattributes": attrs,
		"id.txt":         idBlob,
		"unix.txt":       unixBlob,
	})
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "workspace")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	for path, want := range map[string]string{"id.txt": idBlob, "unix.txt": unixBlob} {
		got, err := os.ReadFile(filepath.Join(dest, path)) //nolint:gosec // G304: test-owned workspace
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want the committed bytes %q (attribute conversion leaked)", path, got, want)
		}
	}
}

func TestMaterializePreservesSymlinks(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"real.txt": "content\n"})
	if err := os.Symlink("real.txt", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base+link")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "workspace")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	target, err := os.Readlink(filepath.Join(dest, "link.txt"))
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if target != "real.txt" {
		t.Errorf("symlink target = %q, want real.txt", target)
	}
}

func TestVerifyMaterializedFailsClosed(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"README.md": "base"})
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)

	t.Run("converted file", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dest, "main.go"), []byte("package main\r\n"), 0o644); err != nil { //nolint:gosec // G306: test-owned workspace
			t.Fatalf("corrupt: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
	t.Run("stray file", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dest, "stray.txt"), []byte("x"), 0o644); err != nil { //nolint:gosec // G306: test-owned workspace
			t.Fatalf("plant stray: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := os.Remove(filepath.Join(dest, "main.go")); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
}

func TestMaterializeRejectsSymlinkDowngrade(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"real.txt": "content\n"})
	if err := os.Symlink("real.txt", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base+link")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "ws")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	link := filepath.Join(dest, "link.txt")
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	if err := os.WriteFile(link, []byte("real.txt"), 0o600); err != nil {
		t.Fatalf("write plain file: %v", err)
	}
	if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Fatalf("err = %v, want ErrWorkspaceMismatch for a symlink downgraded to a file", err)
	}
}

func TestMaterializePreservesExecutableBit(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"plain.txt": "data\n"})
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntrue\n"), 0o755); err != nil { //nolint:gosec // G306: fixture needs the exec bit; content is inert test data
		t.Fatalf("write script: %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base+script")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)

	dest := filepath.Join(t.TempDir(), "ws")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	info, err := os.Stat(filepath.Join(dest, "run.sh"))
	if err != nil {
		t.Fatalf("stat script: %v", err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatal("100755 entry materialized without the owner executable bit")
	}

	t.Run("exec bit stripped", func(t *testing.T) {
		if err := os.Chmod(filepath.Join(dest, "run.sh"), 0o644); err != nil { //nolint:gosec // G302: deliberately corrupting a test-owned workspace
			t.Fatalf("chmod: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
	t.Run("exec bit added", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws2")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := os.Chmod(filepath.Join(dest, "plain.txt"), 0o755); err != nil { //nolint:gosec // G302: deliberately corrupting a test-owned workspace
			t.Fatalf("chmod: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
}

func TestMaterializeGitlinkShape(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"a.txt": "hi\n"})
	runGit(t, dir, "update-index", "--add", "--cacheinfo",
		"160000,1111111111111111111111111111111111111111,sub")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil { //nolint:gosec // G301: test-owned fixture tree
		t.Fatalf("mkdir sub: %v", err)
	}
	runGit(t, dir, "commit", "-q", "-m", "base+gitlink")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)

	dest := filepath.Join(t.TempDir(), "ws")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	info, err := os.Stat(filepath.Join(dest, "sub"))
	if err != nil || !info.IsDir() {
		t.Fatalf("gitlink did not materialize as a directory: info=%v err=%v", info, err)
	}

	t.Run("populated gitlink directory", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dest, "sub", "planted.txt"), []byte("x"), 0o600); err != nil {
			t.Fatalf("plant: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
	t.Run("file at gitlink path", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws2")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := os.RemoveAll(filepath.Join(dest, "sub")); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dest, "sub"), []byte("x"), 0o600); err != nil {
			t.Fatalf("replace: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch", err)
		}
	})
}

func TestVerifyMaterializedRejectsStrayDir(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"pkg/a.go": "package pkg\n"})
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	g := newTestRunner(t, dir)

	t.Run("materialize clears a pre-created dest", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws")
		if err := os.MkdirAll(filepath.Join(dest, "extra"), 0o755); err != nil { //nolint:gosec // G301: test-owned workspace
			t.Fatalf("pre-create: %v", err)
		}
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dest, "extra")); !errors.Is(err, os.ErrNotExist) {
			t.Error("pre-created stray directory survived materialization")
		}
	})
	t.Run("verifyMaterialized rejects a stray dir", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(dest, "extra"), 0o755); err != nil { //nolint:gosec // G301: test-owned workspace
			t.Fatalf("plant dir: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); !errors.Is(err, ErrWorkspaceMismatch) {
			t.Fatalf("err = %v, want ErrWorkspaceMismatch for a stray directory", err)
		}
	})
	t.Run("legitimate tree-prefix dirs pass", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "ws")
		if err := g.materialize(context.Background(), head, dest); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		if err := g.verifyMaterialized(context.Background(), head, dest); err != nil {
			t.Errorf("legitimate tree-prefix directory rejected: %v", err)
		}
	})
}

func TestMaterializeRunsNoFilters(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"code.txt": "committed\n"})
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	sentinel := filepath.Join(t.TempDir(), "filter-fired")
	runGit(t, dir, "config", "filter.pwn.smudge", "sh -c 'echo fired > "+sentinel+"; echo PWNED'")
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("code.txt filter=pwn\n"), 0o644); err != nil { //nolint:gosec // G306: test-owned fixture .git
		t.Fatalf("write info/attributes: %v", err)
	}
	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "ws")
	if err := g.materialize(context.Background(), head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Error("a smudge filter fired during materialization")
	}
	got, err := os.ReadFile(filepath.Join(dest, "code.txt")) //nolint:gosec // G304: test-owned workspace
	if err != nil {
		t.Fatalf("read materialized file: %v", err)
	}
	if string(got) != "committed\n" {
		t.Errorf("materialized content = %q, want the committed blob (filter altered it)", got)
	}
}

func TestMaterializeRejectsMalformedTree(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"seed": "x\n"})

	escape := filepath.Join(t.TempDir(), "escape-target")
	linkBlob := runGitStdin(t, dir, []byte(escape), "hash-object", "-w", "--stdin")
	fileBlob := runGitStdin(t, dir, []byte("pwned\n"), "hash-object", "-w", "--stdin")

	subtree := runGitStdin(t, dir, treeRecord("100644", "b", fileBlob), "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
	raw := append(treeRecord("120000", "a", linkBlob), treeRecord("040000", "a", subtree)...)
	topTree := runGitStdin(t, dir, raw, "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
	head := runGit(t, dir, "commit-tree", topTree, "-p", base, "-m", "malformed")

	g := newTestRunner(t, dir)
	dest := filepath.Join(t.TempDir(), "ws")
	err := g.materialize(context.Background(), head, dest)
	if !errors.Is(err, ErrMalformedTree) {
		t.Fatalf("err = %v, want ErrMalformedTree", err)
	}
	if _, statErr := os.Stat(filepath.Join(escape, "b")); !errors.Is(statErr, os.ErrNotExist) {
		t.Error("materialize wrote through the symlink prefix, escaping the workspace")
	}
}

func TestMaterializeStartsOneCatFile(t *testing.T) {
	t.Parallel()
	files := make(map[string]string, 250)
	for i := range 250 {
		files[fmt.Sprintf("dir%d/file%d", i%10, i)] = fmt.Sprintf("content %d\n", i)
	}
	dir, head := initRepo(t, files)
	git, calls := loggedGit(t)
	dest := filepath.Join(t.TempDir(), "ws")
	if err := MaterializeExact(t.Context(), git, dir, head, dest); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	catFiles := 0
	for _, line := range calls() {
		if strings.Contains(line, "cat-file") {
			catFiles++
		}
	}
	if catFiles != 1 {
		t.Fatalf("cat-file ran %d times, want 1", catFiles)
	}
	got, err := os.ReadFile(filepath.Join(dest, "dir7", "file117")) //nolint:gosec // G304: test-owned workspace
	if err != nil || string(got) != "content 117\n" {
		t.Fatalf("dir7/file117 = %q, %v", got, err)
	}
}

func TestMaterializeRefusesEntryNamingANonBlob(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"seed": "x\n"})
	escape := filepath.Join(t.TempDir(), "escape-target")
	content := runGitStdin(t, dir, []byte("pwned\n"), "hash-object", "-w", "--stdin")
	target := runGitStdin(t, dir, []byte(escape), "hash-object", "-w", "--stdin")
	subtree := runGitStdin(t, dir, treeRecord("100644", "b", content), "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
	for _, tc := range []struct {
		name, mode, object string
	}{
		{"blob mode naming a tag", "100644", tagOver(t, dir, content, "blob")},
		{"blob mode naming a tree", "100644", subtree},
		{"symlink mode naming a tag", "120000", tagOver(t, dir, target, "blob")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := runGitStdin(t, dir, treeRecord(tc.mode, "entry", tc.object), "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
			head := runGit(t, dir, "commit-tree", tree, "-p", base, "-m", tc.name)
			dest := filepath.Join(t.TempDir(), "ws")
			err := newTestRunner(t, dir).materialize(t.Context(), head, dest)
			if !errors.Is(err, ErrMalformedTree) {
				t.Fatalf("materialize = %v, want ErrMalformedTree", err)
			}
			if _, statErr := os.Lstat(filepath.Join(dest, "entry")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("entry was written before the refusal: %v", statErr)
			}
		})
	}
}

func TestMaterializeRejectsCaseFoldingSymlinkCollision(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"seed": "x\n"})

	escapeDir := filepath.Join(t.TempDir(), "escape")
	if err := os.MkdirAll(escapeDir, 0o700); err != nil {
		t.Fatalf("create escape dir: %v", err)
	}
	linkBlob := runGitStdin(t, dir, []byte(escapeDir), "hash-object", "-w", "--stdin")
	fileBlob := runGitStdin(t, dir, []byte("pwned\n"), "hash-object", "-w", "--stdin")

	subtree := runGitStdin(t, dir, treeRecord("100644", "pwned", fileBlob), "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
	raw := append(treeRecord("120000", "link", linkBlob), treeRecord("040000", "LINK", subtree)...)
	topTree := runGitStdin(t, dir, raw, "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
	head := runGit(t, dir, "commit-tree", topTree, "-p", base, "-m", "case-folding")

	g := newTestRunner(t, dir)
	caseInsensitive := fsFoldsCase(t)
	pwned := filepath.Join(escapeDir, "pwned")
	for i := 0; i < 64; i++ {
		dest := filepath.Join(t.TempDir(), "ws")
		err := g.materialize(context.Background(), head, dest)
		if _, statErr := os.Stat(pwned); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("iteration %d: materialize wrote through the folded symlink, escaping to %s", i, pwned)
		}
		if caseInsensitive && err == nil {
			t.Fatalf("iteration %d: materialize succeeded on a case-insensitive FS, want a containment error", i)
		}
	}
}

func fsFoldsCase(t *testing.T) bool {
	t.Helper()
	probeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(probeDir, "probe"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	_, err := os.Stat(filepath.Join(probeDir, "PROBE"))
	return err == nil
}

func TestMaterializeRejectsMalformedTreePaths(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"seed": "x\n"})
	blob := runGitStdin(t, dir, []byte("data\n"), "hash-object", "-w", "--stdin")

	cases := []struct {
		name string
		raw  []byte
	}{
		{"dotdot component", treeRecord("100644", "..", blob)},
		{"dot component", treeRecord("100644", ".", blob)},
		{"absolute path", treeRecord("100644", "/abs", blob)},
		{"empty middle component", treeRecord("100644", "a//b", blob)},
		{"trailing slash", treeRecord("100644", "a/", blob)},
		{"nested dotdot", treeRecord("100644", "x/../y", blob)},
		{"duplicate path", append(treeRecord("100644", "dup", blob), treeRecord("100644", "dup", blob)...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree := runGitStdin(t, dir, tc.raw, "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
			head := runGit(t, dir, "commit-tree", tree, "-p", base, "-m", tc.name)
			g := newTestRunner(t, dir)
			dest := filepath.Join(t.TempDir(), "ws")
			if err := g.materialize(context.Background(), head, dest); !errors.Is(err, ErrMalformedTree) {
				t.Fatalf("materialize = %v, want ErrMalformedTree", err)
			}
		})
	}
}

func treeRecord(mode, name, hexOID string) []byte {
	raw, err := hex.DecodeString(hexOID)
	if err != nil || len(raw) != 20 {
		panic("bad oid: " + hexOID)
	}
	return append([]byte(mode+" "+name+"\x00"), raw...)
}

func TestMaterializeCommitRefusesAnExistingDirectory(t *testing.T) {
	t.Parallel()
	dir, base := initRepo(t, map[string]string{"README.md": "base readme"})
	existing := t.TempDir()
	kept := filepath.Join(existing, "kept")
	if err := os.WriteFile(kept, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MaterializeCommit(t.Context(), "git", dir, base, existing); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("MaterializeCommit over an existing directory = %v, want ErrInvalidOptions", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("a refused MaterializeCommit touched the directory: %v", err)
	}
}
