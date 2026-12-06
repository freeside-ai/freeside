package verify

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

const (
	EnvVerifyBaseSHA = "FREESIDE_VERIFY_BASE_SHA"
	EnvVerifyHeadSHA = "FREESIDE_VERIFY_HEAD_SHA"
)

const historyConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"

type history struct {
	gitDir  string
	baseSHA string
	env     []string
}

func buildHistory(ctx context.Context, g *gitRunner, scratch, treeSHA, baseSHA, headSHA string) (*history, error) {
	if err := rejectGitUnsafePaths(ctx, g, treeSHA); err != nil {
		return nil, err
	}
	out, err := g.run(ctx, nil, "merge-base", "--all", baseSHA, headSHA)
	if err != nil {
		return nil, fmt.Errorf("merge base of %s and %s: %w: %w", baseSHA, headSHA, ErrHistoryUnavailable, err)
	}
	bases, err := shaLines(out)
	if err != nil {
		return nil, err
	}
	if len(bases) != 1 {
		return nil, fmt.Errorf("%s and %s have %d merge bases, want exactly one: %w", baseSHA, headSHA, len(bases), ErrHistoryUnavailable)
	}
	base := bases[0]
	commits, boundary, err := rangeCommits(ctx, g, base, headSHA)
	if err != nil {
		return nil, err
	}
	listed := strings.Join(append(slices.Clone(commits), boundary...), "\n") + "\n"
	objects, err := g.run(ctx, strings.NewReader(listed),
		"rev-list", "--objects", "--no-object-names", "--no-walk=unsorted", "--stdin")
	if err != nil {
		return nil, fmt.Errorf("list history objects: %w", err)
	}
	gitDir := filepath.Join(scratch, "history", ".git")
	packDir := filepath.Join(gitDir, "objects", "pack")
	for _, dir := range []string{packDir, filepath.Join(gitDir, "refs")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create history directory: %w", err)
		}
	}
	if err := writePack(ctx, g, packDir, objects); err != nil {
		return nil, err
	}
	shallow := strings.Join(boundary, "\n") + "\n"
	for name, content := range map[string]string{
		"HEAD":    headSHA + "\n",
		"config":  historyConfig,
		"shallow": shallow,
	} {
		if err := os.WriteFile(filepath.Join(gitDir, name), []byte(content), 0o600); err != nil {
			return nil, fmt.Errorf("write history %s: %w", name, err)
		}
	}
	return &history{
		gitDir:  gitDir,
		baseSHA: base,
		env: []string{
			EnvVerifyBaseSHA + "=" + base,
			EnvVerifyHeadSHA + "=" + headSHA,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=safe.directory",
			"GIT_CONFIG_VALUE_0=*",
		},
	}, nil
}

func writePack(ctx context.Context, g *gitRunner, packDir string, objects []byte) error {
	tmp := filepath.Join(packDir, "incoming.pack")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: a fixed name in the verifier's own scratch
	if err != nil {
		return fmt.Errorf("create history pack: %w", err)
	}
	packErr := g.shared.RunTo(ctx, bytes.NewReader(objects), f, "pack-objects", "-q", "--stdout")
	if closeErr := f.Close(); packErr == nil {
		packErr = closeErr
	}
	if packErr != nil {
		return fmt.Errorf("pack history objects: %w", packErr)
	}
	out, err := g.run(ctx, nil, "index-pack", "--no-rev-index", tmp)
	if err != nil {
		return fmt.Errorf("index history pack: %w", err)
	}
	names, err := shaLines(out)
	if err != nil || len(names) != 1 {
		return fmt.Errorf("index-pack named %q, want one pack: %w", out, ErrGitPlumbing)
	}
	for _, ext := range []string{".pack", ".idx"} {
		from := strings.TrimSuffix(tmp, ".pack") + ext
		if err := os.Rename(from, filepath.Join(packDir, "pack-"+names[0]+ext)); err != nil {
			return fmt.Errorf("name history pack: %w", err)
		}
	}
	return nil
}

func rangeCommits(ctx context.Context, g *gitRunner, base, head string) (commits, boundary []string, err error) {
	commits, boundary, err = walkWithBoundary(ctx, g, base+".."+head)
	if err != nil {
		return nil, nil, err
	}
	older := slices.DeleteFunc(slices.Clone(boundary), func(sha string) bool { return sha == base })
	if len(older) == 0 {
		return commits, []string{base}, nil
	}
	out, err := g.run(ctx, nil, append([]string{"merge-base", "--octopus", "--all", base}, older...)...)
	if err != nil {
		return nil, nil, fmt.Errorf("common ancestor of base %s and merged-in commits %s: %w: %w", base, strings.Join(older, ", "), ErrHistoryUnavailable, err)
	}
	bottoms, err := shaLines(out)
	if err != nil {
		return nil, nil, err
	}
	return walkWithBoundary(ctx, g, append([]string{head, "--not"}, bottoms...)...)
}

func walkWithBoundary(ctx context.Context, g *gitRunner, revs ...string) (commits, boundary []string, err error) {
	out, err := g.run(ctx, nil, append([]string{"rev-list", "--boundary"}, revs...)...)
	if err != nil {
		return nil, nil, fmt.Errorf("list history commits: %w", err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		sha, isBoundary := strings.CutPrefix(line, "-")
		if !pathfold.ValidSHA1Hex(sha) {
			return nil, nil, fmt.Errorf("unparseable rev-list line %q: %w", line, ErrGitPlumbing)
		}
		if isBoundary {
			boundary = append(boundary, sha)
		} else {
			commits = append(commits, sha)
		}
	}
	slices.Sort(boundary)
	return commits, slices.Compact(boundary), nil
}

func rejectGitUnsafePaths(ctx context.Context, g *gitRunner, treeSHA string) error {
	entries, gitlinks, err := g.listTree(ctx, treeSHA)
	if err != nil {
		return err
	}
	for _, p := range append(slices.Collect(maps.Keys(entries)), gitlinks...) {
		for _, seg := range strings.Split(p, "/") {
			if importer.GitUnsafeComponent(seg) {
				return fmt.Errorf("tree path %q has component %q, which a history command's .git would collide with: %w: %w", p, seg, ErrHistoryUnavailable, ErrMalformedTree)
			}
		}
	}
	return nil
}

func (h *history) base() string {
	if h == nil {
		return ""
	}
	return h.baseSHA
}

func (h *history) install(workspace string) error {
	if err := os.CopyFS(filepath.Join(workspace, ".git"), os.DirFS(h.gitDir)); err != nil {
		return fmt.Errorf("install history into workspace: %w", err)
	}
	return nil
}

func shaLines(out []byte) ([]string, error) {
	var shas []string
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		if !pathfold.ValidSHA1Hex(line) {
			return nil, fmt.Errorf("unparseable object name %q: %w", line, ErrGitPlumbing)
		}
		shas = append(shas, line)
	}
	return shas, nil
}
