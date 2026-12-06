package verify

import (
	"context"
	"errors"
	"fmt"
	"os"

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
	content, state, err := r.runner.blobAt(ctx, commitSHA, path, max)
	if err != nil {
		return nil, false, fmt.Errorf("read %s at %s: %w", path, commitSHA, err)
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
		path, commitSHA, max, ErrCommitFileUnreadable)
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
