package verify

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type gitRunner struct {
	shared  *gitrun.Runner
	objects *gitrun.ObjectReader
}

var verifyConfig = []string{
	"-c", "core.autocrlf=false",
	"-c", "core.eol=lf",
}

const emptyTreeSHA1 = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

func newGitRunner(ctx context.Context, gitPath, checkoutDir, scratch string) (*gitRunner, error) {
	shared, err := gitrun.New(gitrun.Options{
		GitPath:     gitPath,
		Scratch:     scratch,
		Class:       ErrGitPlumbing,
		ConfigExtra: verifyConfig,
		EnvExtra: []string{
			"GIT_ATTR_SOURCE=" + emptyTreeSHA1,
			"GIT_LITERAL_PATHSPECS=1",
		},
	})
	if err != nil {
		return nil, err
	}
	format, err := shared.PinCheckout(ctx, checkoutDir)
	if err != nil {
		return nil, err
	}
	if format != "sha1" {
		return nil, fmt.Errorf("checkout object format %q: %w", format, ErrUnsupportedRepo)
	}
	return &gitRunner{shared: shared, objects: shared.Objects(ctx)}, nil
}

func (g *gitRunner) close() {
	_ = g.objects.Close()
}

func (g *gitRunner) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	return g.shared.Run(ctx, stdin, args...)
}

type blobState int

const (
	blobPresent blobState = iota
	blobAbsent
	blobNotRegular
	blobTooLarge
)

func (g *gitRunner) treeAt(ctx context.Context, commitSHA, path string) (string, blobState, error) {
	out, err := g.run(ctx, nil, "ls-tree", "-z", "--full-tree", commitSHA, "--", path)
	if err != nil {
		return "", blobAbsent, err
	}
	rec, _, _ := strings.Cut(string(out), "\x00")
	if rec == "" {
		return "", blobAbsent, nil
	}
	meta, name, ok := strings.Cut(rec, "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 3 || name != path {
		return "", blobAbsent, fmt.Errorf("unparseable ls-tree record %q: %w", rec, ErrGitPlumbing)
	}
	if fields[0] != "040000" || fields[1] != "tree" || !pathfold.ValidSHA1Hex(fields[2]) {
		return "", blobNotRegular, nil
	}
	return fields[2], blobPresent, nil
}

type listedEntry struct {
	mode, objectType, oid, size string
}

func parseLongTreeRecord(rec string) (listedEntry, string, error) {
	meta, name, ok := strings.Cut(rec, "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 4 {
		return listedEntry{}, "", fmt.Errorf("unparseable ls-tree record %q: %w", rec, ErrGitPlumbing)
	}
	return listedEntry{mode: fields[0], objectType: fields[1], oid: fields[2], size: fields[3]}, name, nil
}

func (g *gitRunner) blobAt(ctx context.Context, commitSHA, path string, max int64) ([]byte, blobState, error) {
	out, err := g.run(ctx, nil, "ls-tree", "-z", "-l", "--full-tree", commitSHA, "--", path)
	if err != nil {
		return nil, blobAbsent, err
	}
	rec, _, _ := strings.Cut(string(out), "\x00")
	if rec == "" {
		return nil, blobAbsent, nil
	}
	entry, _, err := parseLongTreeRecord(rec)
	if err != nil {
		return nil, blobAbsent, err
	}
	return g.readEntry(ctx, entry, path, max)
}

func (g *gitRunner) listAt(ctx context.Context, commitSHA string, paths []string) (map[string]listedEntry, error) {
	args := append([]string{"ls-tree", "-z", "-l", "-t", "--full-tree", commitSHA, "--"}, paths...)
	out, err := g.run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	entries := map[string]listedEntry{}
	if len(out) == 0 {
		return entries, nil
	}
	for rec := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		entry, name, err := parseLongTreeRecord(rec)
		if err != nil {
			return nil, err
		}
		if _, listed := entries[name]; listed || !slices.Contains(paths, name) {
			continue
		}
		entries[name] = entry
	}
	return entries, nil
}

func (g *gitRunner) readListed(
	ctx context.Context, entries map[string]listedEntry, path string, max int64,
) ([]byte, blobState, error) {
	entry, listed := entries[path]
	if !listed {
		return nil, blobAbsent, nil
	}
	return g.readEntry(ctx, entry, path, max)
}

func (g *gitRunner) readEntry(ctx context.Context, entry listedEntry, path string, max int64) ([]byte, blobState, error) {
	if entry.objectType != "blob" || (entry.mode != "100644" && entry.mode != "100755") {
		return nil, blobNotRegular, nil
	}
	size, err := strconv.ParseInt(entry.size, 10, 64)
	if err != nil {
		return nil, blobAbsent, fmt.Errorf("unparseable ls-tree size %q: %w", entry.size, ErrGitPlumbing)
	}
	if size > max {
		return nil, blobTooLarge, nil
	}
	info, body, err := g.objects.Open(ctx, entry.oid)
	if err != nil {
		return nil, blobAbsent, err
	}
	if info.Type != gitrun.ObjectBlob || info.Size != size {
		return nil, blobAbsent, fmt.Errorf("%s names a %s of %d bytes, listed as a blob of %d: %w",
			path, info.Type, info.Size, size, ErrMalformedTree)
	}
	content, err := io.ReadAll(body)
	if err != nil {
		return nil, blobAbsent, err
	}
	return content, blobPresent, nil
}
