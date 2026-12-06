package verify

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // G505: sha1 is git's object identity under the enforced sha1 format, not a cryptographic protection; content trust rides the importer's sha256 audit
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
)

func (g *gitRunner) verifyHead(ctx context.Context, headSHA string) error {
	out, err := g.run(ctx, nil, "rev-parse", "--verify", headSHA+"^{commit}")
	if err != nil {
		return fmt.Errorf("head %s is not a commit in the checkout: %w: %w", headSHA, ErrHeadMismatch, err)
	}
	if got := strings.TrimSpace(string(out)); got != headSHA {
		return fmt.Errorf("head %s resolved to %s: %w", headSHA, got, ErrHeadMismatch)
	}
	return nil
}

func (g *gitRunner) materialize(ctx context.Context, headSHA, dest string) error {
	if err := g.verifyHead(ctx, headSHA); err != nil {
		return err
	}
	entries, gitlinks, err := g.listTree(ctx, headSHA)
	if err != nil {
		return err
	}
	if err := rejectPrefixConflicts(entries, gitlinks); err != nil {
		return err
	}
	if err := os.RemoveAll(dest); err != nil {
		return fmt.Errorf("clear verification workspace: %w", err)
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return fmt.Errorf("create verification workspace: %w", err)
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("open verification workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()
	for p, e := range entries {
		if err := g.writeTreeEntry(ctx, root, p, e); err != nil {
			return err
		}
	}
	for _, gl := range gitlinks {
		if err := root.MkdirAll(filepath.FromSlash(gl), 0o700); err != nil {
			return fmt.Errorf("create gitlink dir %s: %w", gl, err)
		}
	}
	return g.verifyMaterialized(ctx, headSHA, dest)
}

func (g *gitRunner) verifyMaterialized(ctx context.Context, headSHA, dest string) error {
	want, gitlinks, err := g.listTree(ctx, headSHA)
	if err != nil {
		return err
	}
	for path, entry := range want {
		got, err := materializedBlobOID(filepath.Join(dest, filepath.FromSlash(path)), entry.mode)
		if err != nil {
			return fmt.Errorf("workspace %s: %w: %w", path, err, ErrWorkspaceMismatch)
		}
		if got != entry.oid {
			return fmt.Errorf("workspace %s holds %s, head tree has %s: %w", path, got, entry.oid, ErrWorkspaceMismatch)
		}
	}
	for _, path := range gitlinks {
		if err := verifyGitlinkShape(filepath.Join(dest, filepath.FromSlash(path))); err != nil {
			return fmt.Errorf("workspace %s: %w: %w", path, err, ErrWorkspaceMismatch)
		}
	}
	return walkForStrays(dest, want, gitlinks)
}

func legitDirs(want map[string]treeEntry, gitlinks []string) map[string]struct{} {
	dirs := map[string]struct{}{".": {}}
	add := func(p string) {
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = struct{}{}
		}
	}
	for p := range want {
		add(p)
	}
	for _, p := range gitlinks {
		add(p)
		dirs[p] = struct{}{}
	}
	return dirs
}

func verifyGitlinkShape(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("gitlink entry materialized as %s, want an empty directory", info.Mode())
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("gitlink directory holds %d entries, want none", len(entries))
	}
	return nil
}

type treeEntry struct {
	mode string
	oid  string
}

func (g *gitRunner) listTree(ctx context.Context, commitSHA string) (map[string]treeEntry, []string, error) {
	out, err := g.run(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", commitSHA)
	if err != nil {
		return nil, nil, err
	}
	entries := make(map[string]treeEntry)
	var gitlinks []string
	seen := map[string]struct{}{}
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, pathBytes, ok := bytes.Cut(rec, []byte{'\t'})
		fields := strings.Fields(string(meta))
		if !ok || len(fields) != 3 {
			return nil, nil, fmt.Errorf("unparseable ls-tree record %q: %w", rec, ErrGitPlumbing)
		}
		p := string(pathBytes)
		if err := validateTreePath(p); err != nil {
			return nil, nil, err
		}
		if _, dup := seen[p]; dup {
			return nil, nil, fmt.Errorf("malformed tree: duplicate path %q: %w", p, ErrMalformedTree)
		}
		seen[p] = struct{}{}
		if fields[0] == "160000" {
			gitlinks = append(gitlinks, p)
			continue
		}
		entries[p] = treeEntry{mode: fields[0], oid: fields[2]}
	}
	return entries, gitlinks, nil
}

func validateTreePath(p string) error {
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "":
			return fmt.Errorf("malformed tree: path %q has an empty or absolute component: %w", p, ErrMalformedTree)
		case ".", "..":
			return fmt.Errorf("malformed tree: path %q has a %q component: %w", p, seg, ErrMalformedTree)
		}
	}
	return nil
}

func rejectPrefixConflicts(entries map[string]treeEntry, gitlinks []string) error {
	all := make(map[string]struct{}, len(entries)+len(gitlinks))
	for p := range entries {
		all[p] = struct{}{}
	}
	for _, p := range gitlinks {
		all[p] = struct{}{}
	}
	for p := range all {
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			if _, ok := all[d]; ok {
				return fmt.Errorf("malformed tree: %q is nested under entry %q: %w", p, d, ErrMalformedTree)
			}
		}
	}
	return nil
}

func (g *gitRunner) writeTreeEntry(ctx context.Context, root *os.Root, treePath string, e treeEntry) error {
	name := filepath.FromSlash(treePath)
	if err := root.MkdirAll(filepath.FromSlash(path.Dir(treePath)), 0o700); err != nil {
		return fmt.Errorf("create workspace dir for %s: %w", treePath, err)
	}
	info, body, err := g.objects.Open(ctx, e.oid)
	if err != nil {
		return err
	}
	if info.Type != gitrun.ObjectBlob {
		return fmt.Errorf("malformed tree: %s entry %s names a %s: %w", e.mode, treePath, info.Type, ErrMalformedTree)
	}
	if e.mode == "120000" {
		target, err := io.ReadAll(body)
		if err != nil {
			return err
		}
		if err := root.Symlink(string(target), name); err != nil {
			return fmt.Errorf("materialize symlink %s: %w", treePath, err)
		}
		return nil
	}
	perm := os.FileMode(0o644)
	if e.mode == "100755" {
		perm = 0o755
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("materialize %s: %w", treePath, err)
	}
	_, copyErr := io.Copy(f, body)
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("materialize %s: %w", treePath, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("materialize %s: %w", treePath, closeErr)
	}
	return nil
}

func walkForStrays(destPath string, want map[string]treeEntry, gitlinks []string) error {
	dirs := legitDirs(want, gitlinks)
	return filepath.WalkDir(destPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk workspace: %w: %w", err, ErrWorkspaceMismatch)
		}
		rel, err := filepath.Rel(destPath, p)
		if err != nil {
			return fmt.Errorf("walk workspace: %w: %w", err, ErrWorkspaceMismatch)
		}
		key := filepath.ToSlash(rel)
		if d.IsDir() {
			if _, ok := dirs[key]; !ok {
				return fmt.Errorf("workspace holds directory %s, which the head tree does not: %w", rel, ErrWorkspaceMismatch)
			}
			return nil
		}
		if _, ok := want[key]; !ok {
			return fmt.Errorf("workspace holds %s, which the head tree does not: %w", rel, ErrWorkspaceMismatch)
		}
		return nil
	})
}

func materializedBlobOID(path, mode string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	isSymlink := info.Mode()&os.ModeSymlink != 0
	var content []byte
	switch mode {
	case "120000":
		if !isSymlink {
			return "", fmt.Errorf("symlink entry materialized as %s (symlinks unsupported here)", info.Mode())
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		content = []byte(target)
	default:
		if isSymlink {
			return "", fmt.Errorf("regular entry materialized as a symlink")
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("regular entry materialized as %s", info.Mode())
		}
		ownerExec := info.Mode().Perm()&0o100 != 0
		if wantExec := mode == "100755"; ownerExec != wantExec {
			return "", fmt.Errorf("mode %s entry materialized with permissions %s", mode, info.Mode().Perm())
		}
		content, err = os.ReadFile(path) //nolint:gosec // G304: path is dest-joined from the head tree's own entries
		if err != nil {
			return "", err
		}
	}
	h := sha1.New() //nolint:gosec // G401: git object identity, not a cryptographic protection (see the import note)
	h.Write([]byte("blob " + strconv.Itoa(len(content))))
	h.Write([]byte{0})
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil)), nil
}
