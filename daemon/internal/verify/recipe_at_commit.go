package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type CommitReader struct {
	runner  *gitRunner
	scratch string
}

func OpenCommitReader(ctx context.Context, gitPath, checkoutDir string) (*CommitReader, error) {
	scratch, err := os.MkdirTemp("", "freeside-commit-read-*")
	if err != nil {
		return nil, fmt.Errorf("create commit-read scratch: %w", err)
	}
	runner, err := newGitRunner(ctx, gitPath, checkoutDir, scratch)
	if err != nil {
		_ = os.RemoveAll(scratch)
		return nil, fmt.Errorf("open checkout: %w", err)
	}
	return &CommitReader{runner: runner, scratch: scratch}, nil
}

func (r *CommitReader) Close() {
	r.runner.close()
	_ = os.RemoveAll(r.scratch)
}

func ReadRecipeAtCommit(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	commitSHA string,
) ([]byte, error) {
	content, present, err := ReadFileAtCommit(
		ctx, gitPath, checkoutDir, commitSHA, DefaultRecipePath, DefaultMaxRecipeBytes)
	if errors.Is(err, ErrCommitFileUnreadable) || (err == nil && !present) {
		return nil, fmt.Errorf(
			"recipe at %s is absent, non-regular, or over the size limit: %w",
			commitSHA, ErrRecipeUnreadable)
	}
	if err != nil {
		return nil, err
	}
	return content, nil
}

func ReadFileAtCommit(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	commitSHA string,
	path string,
	max int64,
) (content []byte, present bool, err error) {
	if !pathfold.ValidSHA1Hex(commitSHA) {
		return nil, false, fmt.Errorf("commit %q: %w", commitSHA, ErrInvalidOptions)
	}
	if path == "" || max <= 0 {
		return nil, false, fmt.Errorf("read %q within %d bytes: %w", path, max, ErrInvalidOptions)
	}
	reader, err := OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return nil, false, err
	}
	defer reader.Close()
	return reader.ReadFile(ctx, commitSHA, path, max)
}

func (r *CommitReader) ReadFile(ctx context.Context, commitSHA, path string, max int64) ([]byte, bool, error) {
	if !pathfold.ValidSHA1Hex(commitSHA) {
		return nil, false, fmt.Errorf("commit %q: %w", commitSHA, ErrInvalidOptions)
	}
	if path == "" || max <= 0 {
		return nil, false, fmt.Errorf("read %q within %d bytes: %w", path, max, ErrInvalidOptions)
	}
	files, err := r.ListFiles(ctx, commitSHA, []string{path})
	if err != nil {
		return nil, false, err
	}
	return files.Read(ctx, path, max)
}

type CommitFiles struct {
	runner    *gitRunner
	commitSHA string
	paths     []string
	entries   map[string]listedEntry
}

func (r *CommitReader) ListFiles(ctx context.Context, commitSHA string, paths []string) (*CommitFiles, error) {
	if !pathfold.ValidSHA1Hex(commitSHA) {
		return nil, fmt.Errorf("commit %q: %w", commitSHA, ErrInvalidOptions)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("list no paths at %s: %w", commitSHA, ErrInvalidOptions)
	}
	if slices.Contains(paths, "") {
		return nil, fmt.Errorf("read %q: %w", "", ErrInvalidOptions)
	}
	paths = slices.Clone(paths)
	entries, err := r.runner.listAt(ctx, commitSHA, paths)
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", strings.Join(paths, ", "), commitSHA, err)
	}
	return &CommitFiles{runner: r.runner, commitSHA: commitSHA, paths: paths, entries: entries}, nil
}

func (f *CommitFiles) Read(ctx context.Context, path string, max int64) ([]byte, bool, error) {
	if max <= 0 {
		return nil, false, fmt.Errorf("read %q within %d bytes: %w", path, max, ErrInvalidOptions)
	}
	if !slices.Contains(f.paths, path) {
		return nil, false, fmt.Errorf("read %q, which the listing at %s does not hold: %w",
			path, f.commitSHA, ErrInvalidOptions)
	}
	content, state, err := f.runner.readListed(ctx, f.entries, path, max)
	if err != nil {
		return nil, false, fmt.Errorf("read %s at %s: %w", path, f.commitSHA, err)
	}
	switch state {
	case blobPresent:
		return content, true, nil
	case blobAbsent:
		return nil, false, nil
	case blobNotRegular, blobTooLarge:
	}
	return nil, false, fmt.Errorf(
		"%s at %s is non-regular or over the %d-byte limit: %w",
		path, f.commitSHA, max, ErrCommitFileUnreadable)
}

func (r *CommitReader) TreeAt(ctx context.Context, commitSHA, path string) (string, bool, error) {
	if !pathfold.ValidSHA1Hex(commitSHA) {
		return "", false, fmt.Errorf("commit %q: %w", commitSHA, ErrInvalidOptions)
	}
	if path == "" {
		return "", false, fmt.Errorf("tree path: %w", ErrInvalidOptions)
	}
	oid, state, err := r.runner.treeAt(ctx, commitSHA, path)
	if err != nil {
		return "", false, fmt.Errorf("read tree %s at %s: %w", path, commitSHA, err)
	}
	switch state {
	case blobPresent:
		return oid, true, nil
	case blobAbsent:
		return "", false, nil
	case blobNotRegular, blobTooLarge:
	}
	return "", false, fmt.Errorf("%s at %s is not a tree: %w", path, commitSHA, ErrCommitFileUnreadable)
}

func MaterializeCommit(ctx context.Context, gitPath, checkoutDir, commitSHA, dest string) error {
	if !pathfold.ValidSHA1Hex(commitSHA) {
		return fmt.Errorf("commit %q: %w", commitSHA, ErrInvalidOptions)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("tree directory %s already exists or can't be read: %w", dest, ErrInvalidOptions), err)
	}
	reader, err := OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return err
	}
	defer reader.Close()
	return reader.runner.materialize(ctx, commitSHA, dest)
}
