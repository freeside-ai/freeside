package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
)

func deriveDiffStats(
	ctx context.Context, workDir, checkoutDir, baseSHA, headSHA string,
) (*domain.DiffStats, error) {
	scratch, err := os.MkdirTemp(workDir, ".diff-stats-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return nil, err
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return nil, fmt.Errorf("bind diff-stats checkout: %w", err)
	}
	return numstatDiffStats(ctx, runner, baseSHA, baseSHA, headSHA)
}

func deriveDiffStatsFromPatch(
	ctx context.Context, workDir, checkoutDir, patchBaseSHA string, patch []byte,
	wantTree, absentSHA, headSHA string,
) (*domain.DiffStats, error) {
	scratch, err := os.MkdirTemp(workDir, ".diff-stats-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, got, err := patchedTree(ctx, scratch, checkoutDir, patchBaseSHA, patch)
	if err != nil {
		return nil, err
	}
	if got != wantTree {
		return nil, fmt.Errorf("rebuilt tree %q for %q, want %q: %w",
			got, absentSHA, wantTree, domain.ErrParentKeyMismatch)
	}
	return numstatDiffStats(ctx, runner, wantTree, absentSHA, headSHA)
}

func patchedTree(
	ctx context.Context, scratch, checkoutDir, patchBaseSHA string, patch []byte,
) (*gitrun.Runner, string, error) {
	probe, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return nil, "", err
	}
	checkoutObjects, err := probe.Run(
		ctx, nil, "-C", checkoutDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, "", fmt.Errorf("resolve patched-tree object directory: %w", err)
	}
	objects := filepath.Join(scratch, "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		return nil, "", err
	}
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch, EnvExtra: []string{
		"GIT_OBJECT_DIRECTORY=" + objects,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + quoteAlternateObjectDirectory(
			strings.TrimSuffix(string(checkoutObjects), "\n")),
	}})
	if err != nil {
		return nil, "", err
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return nil, "", fmt.Errorf("bind patched-tree checkout: %w", err)
	}
	if _, err := runner.Run(ctx, nil, "read-tree", patchBaseSHA); err != nil {
		return nil, "", fmt.Errorf("read patched-tree base: %w", err)
	}
	if len(patch) > 0 {
		if _, err := runner.Run(
			ctx, bytes.NewReader(patch), "apply", "--cached", "--binary", "-",
		); err != nil {
			return nil, "", fmt.Errorf("apply patched-tree patch: %w", err)
		}
	}
	tree, err := runner.Run(ctx, nil, "write-tree")
	if err != nil {
		return nil, "", fmt.Errorf("write patched tree: %w", err)
	}
	return runner, strings.TrimSpace(string(tree)), nil
}

func quoteAlternateObjectDirectory(path string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
}

func numstatDiffStats(
	ctx context.Context, runner *gitrun.Runner, from, baseSHA, headSHA string,
) (*domain.DiffStats, error) {
	out, err := runner.Run(
		ctx, nil, "diff", "--numstat", "--no-renames", "-z", "--no-ext-diff", "--no-textconv",
		from, headSHA, "--",
	)
	if err != nil {
		return nil, fmt.Errorf("derive diff stats: %w", err)
	}
	stats := &domain.DiffStats{BaseSHA: baseSHA, HeadSHA: headSHA}
	for _, record := range bytes.Split(out, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		fields := bytes.SplitN(record, []byte{'\t'}, 3)
		if len(fields) != 3 || len(fields[2]) == 0 {
			return nil, fmt.Errorf("parse git diff --numstat record: %w", domain.ErrCardFactInconsistent)
		}
		additions, err := parseNumstatCount(fields[0])
		if err != nil {
			return nil, err
		}
		deletions, err := parseNumstatCount(fields[1])
		if err != nil {
			return nil, err
		}
		stats.FilesChanged++
		stats.Additions += additions
		stats.Deletions += deletions
	}
	if err := stats.Validate(); err != nil {
		return nil, err
	}
	return stats, nil
}

func parseNumstatCount(value []byte) (int, error) {
	if bytes.Equal(value, []byte("-")) {
		return 0, nil
	}
	parsed, err := strconv.Atoi(string(value))
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("parse git diff --numstat count %q: %w", value, domain.ErrCardFactInconsistent)
	}
	return parsed, nil
}
