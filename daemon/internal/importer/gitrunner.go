package importer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type gitRunner struct {
	shared  *gitrun.Runner
	objects *gitrun.ObjectReader
}

var importConfig = []string{
	"-c", "i18n.commitEncoding=UTF-8",
	"-c", "commit.gpgsign=false",
}

func newGitRunner(ctx context.Context, opts Options, checkoutDir, scratch string) (*gitRunner, error) {
	when := opts.CommitDate
	if when.IsZero() {
		when = time.Now()
	}
	date := strconv.FormatInt(when.Unix(), 10) + " +0000"
	shared, err := gitrun.New(gitrun.Options{
		GitPath:     opts.GitPath,
		Scratch:     scratch,
		Class:       ErrGitPlumbing,
		ConfigExtra: importConfig,
		EnvExtra: []string{
			"GIT_AUTHOR_NAME=" + opts.AuthorName,
			"GIT_AUTHOR_EMAIL=" + opts.AuthorEmail,
			"GIT_AUTHOR_DATE=" + date,
			"GIT_COMMITTER_NAME=" + opts.AuthorName,
			"GIT_COMMITTER_EMAIL=" + opts.AuthorEmail,
			"GIT_COMMITTER_DATE=" + date,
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

func (g *gitRunner) verifyBaseCommit(ctx context.Context, baseSHA string) error {
	out, err := g.run(ctx, nil, "rev-parse", "--verify", baseSHA+"^{commit}")
	if err != nil {
		return fmt.Errorf("base %s is not a commit in the checkout: %w: %w", baseSHA, ErrBaseMismatch, err)
	}
	if got := strings.TrimSpace(string(out)); got != baseSHA {
		return fmt.Errorf("base %s resolved to %s: %w", baseSHA, got, ErrBaseMismatch)
	}
	return nil
}

func (g *gitRunner) verifyBase(ctx context.Context, baseSHA string) error {
	if err := g.verifyBaseCommit(ctx, baseSHA); err != nil {
		return err
	}
	out, err := g.run(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head := strings.TrimSpace(string(out)); head != baseSHA {
		return fmt.Errorf("checkout HEAD %s is not the enforced base %s: %w", head, baseSHA, ErrBaseMismatch)
	}
	return nil
}

type treeEntry struct {
	mode string
	oid  string
}

func (g *gitRunner) baseTree(ctx context.Context, baseSHA string) (map[string]treeEntry, error) {
	out, err := g.run(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", baseSHA)
	if err != nil {
		return nil, err
	}
	tree := make(map[string]treeEntry)
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, path, ok := bytes.Cut(rec, []byte{'\t'})
		fields := strings.Fields(string(meta))
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("unparseable ls-tree record %q: %w", rec, ErrGitPlumbing)
		}
		tree[string(path)] = treeEntry{mode: fields[0], oid: fields[2]}
	}
	return tree, nil
}

func (g *gitRunner) blobContent(ctx context.Context, oid string) ([]byte, error) {
	r, err := g.openBlob(ctx, oid)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func (g *gitRunner) blobSize(ctx context.Context, oid string) (int64, error) {
	info, err := g.objects.Info(ctx, oid)
	if err != nil {
		return 0, err
	}
	if err := requireBlob(info); err != nil {
		return 0, err
	}
	return info.Size, nil
}

func (g *gitRunner) blobDigest(ctx context.Context, oid string) (export.Digest, int64, error) {
	r, err := g.openBlob(ctx, oid)
	if err != nil {
		return "", 0, err
	}
	h := newBlobHasher()
	if _, err := io.Copy(h, r); err != nil {
		return "", 0, err
	}
	return h.digest(), h.size, nil
}

func (g *gitRunner) openBlob(ctx context.Context, oid string) (io.Reader, error) {
	info, r, err := g.objects.Open(ctx, oid)
	if err != nil {
		return nil, err
	}
	if err := requireBlob(info); err != nil {
		return nil, err
	}
	return r, nil
}

func requireBlob(info gitrun.ObjectInfo) error {
	if info.Type != gitrun.ObjectBlob {
		return fmt.Errorf("base object %s is a %s, not a blob: %w", info.ID, info.Type, ErrGitPlumbing)
	}
	return nil
}

func (g *gitRunner) blobMatchesDigest(ctx context.Context, oid string, digest export.Digest, size int64) (bool, error) {
	objectSize, err := g.blobSize(ctx, oid)
	if err != nil {
		return false, err
	}
	if objectSize != size {
		return false, nil
	}
	got, _, err := g.blobDigest(ctx, oid)
	if err != nil {
		return false, err
	}
	return got == digest, nil
}

func (g *gitRunner) ingestBlobs(ctx context.Context, digests []export.Digest, expected map[export.Digest]blobInfo) (map[export.Digest]string, error) {
	if len(digests) == 0 {
		return map[export.Digest]string{}, nil
	}
	var in bytes.Buffer
	for _, d := range digests {
		info, ok := expected[d]
		if !ok {
			return nil, fmt.Errorf("blob %s has no verified metadata: %w", d, ErrTreeMismatch)
		}
		if info.verifiedPath == "" {
			return nil, fmt.Errorf("blob %s has no verified snapshot: %w", d, ErrTreeMismatch)
		}
		in.WriteString(info.verifiedPath)
		in.WriteByte('\n')
	}
	out, err := g.run(ctx, &in, "hash-object", "-w", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	oids := strings.Fields(string(out))
	if len(oids) != len(digests) {
		return nil, fmt.Errorf("ingested %d objects for %d blobs: %w", len(oids), len(digests), ErrGitPlumbing)
	}
	m := make(map[export.Digest]string, len(digests))
	for i, d := range digests {
		m[d] = oids[i]
	}
	if err := g.verifyIngestedBlobs(ctx, digests, expected, m); err != nil {
		return nil, err
	}
	return m, nil
}

func (g *gitRunner) verifyIngestedBlobs(ctx context.Context, digests []export.Digest, expected map[export.Digest]blobInfo, ingested map[export.Digest]string) error {
	for _, d := range digests {
		info, ok := expected[d]
		if !ok {
			return fmt.Errorf("blob %s has no verified metadata: %w", d, ErrTreeMismatch)
		}
		oid, ok := ingested[d]
		if !ok || oid != info.gitOID {
			return fmt.Errorf("blob %s ingested as %s, verification expected %s: %w", d, oid, info.gitOID, ErrTreeMismatch)
		}
		matches, err := g.blobMatchesDigest(ctx, oid, d, info.size)
		if err != nil {
			return err
		}
		if !matches {
			return fmt.Errorf("ingested git object %s does not hold verified blob %s: %w", oid, d, ErrDigestMismatch)
		}
	}
	return nil
}

func (g *gitRunner) readTree(ctx context.Context, baseSHA string) error {
	_, err := g.run(ctx, nil, "read-tree", baseSHA)
	return err
}

func (g *gitRunner) applyIndex(ctx context.Context, records []string) error {
	var in bytes.Buffer
	for _, r := range records {
		in.WriteString(r)
		in.WriteByte(0)
	}
	_, err := g.run(ctx, &in, "update-index", "-z", "--index-info")
	return err
}

func (g *gitRunner) writeTree(ctx context.Context) (string, error) {
	out, err := g.run(ctx, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

type diffRecord struct {
	path    string
	status  string
	newMode string
	newOID  string
}

func (g *gitRunner) diffTree(ctx context.Context, baseSHA, treeSHA string) ([]diffRecord, error) {
	out, err := g.run(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", baseSHA, treeSHA)
	if err != nil {
		return nil, err
	}
	tokens := bytes.Split(out, []byte{0})
	var recs []diffRecord
	for i := 0; i+1 < len(tokens); i += 2 {
		meta := string(tokens[i])
		if !strings.HasPrefix(meta, ":") {
			return nil, fmt.Errorf("unparseable diff-tree record %q: %w", meta, ErrGitPlumbing)
		}
		fields := strings.Fields(meta[1:])
		if len(fields) != 5 {
			return nil, fmt.Errorf("unparseable diff-tree record %q: %w", meta, ErrGitPlumbing)
		}
		recs = append(recs, diffRecord{
			path:    string(tokens[i+1]),
			status:  fields[4],
			newMode: fields[1],
			newOID:  fields[3],
		})
	}
	return recs, nil
}

func (g *gitRunner) commitTree(ctx context.Context, treeSHA, parentSHA, message string) (string, error) {
	stdinMessage := message
	if !strings.HasSuffix(stdinMessage, "\n") {
		stdinMessage += "\n"
	}
	out, err := g.run(ctx, strings.NewReader(stdinMessage), "commit-tree", treeSHA, "-p", parentSHA)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *gitRunner) refValue(ctx context.Context, ref string) (string, error) {
	out, err := g.run(ctx, nil, "for-each-ref", "--format=%(objectname)", "--count=1", ref)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(out))
	if value != "" && !pathfold.ValidSHA1Hex(value) {
		return "", fmt.Errorf("ref %s resolved to invalid object name %q: %w", ref, value, ErrGitPlumbing)
	}
	return value, nil
}

func (g *gitRunner) updateRefCAS(ctx context.Context, ref, commitSHA, oldSHA string) error {
	if oldSHA == "" {
		oldSHA = nullOID
	}
	_, err := g.run(ctx, nil, "update-ref", ref, commitSHA, oldSHA)
	return err
}
