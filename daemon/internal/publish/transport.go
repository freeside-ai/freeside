package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
)

var ErrRemoteMissingBase = errors.New("remote does not hold the requested base commit")

const (
	transportBaseRef   = "refs/freeside/base"
	transportAnchorRef = "refs/freeside/import-base"
)

type Transport struct {
	tokens        TokenSource
	gitPath       string
	remoteBase    string
	scheme        string
	credentialDir string
	mirrors       *gitMirrors
	publisher     *Publisher
}

type TransportOptions struct {
	GitPath       string
	RemoteBase    string
	CredentialDir string
	MirrorDir     string
}

func NewTransport(ts TokenSource, opts TransportOptions) (*Transport, error) {
	if ts == nil {
		return nil, errors.New("transport: nil token source")
	}
	gitPath := opts.GitPath
	if gitPath == "" {
		gitPath = "git"
	}
	remoteBase := opts.RemoteBase
	if remoteBase == "" {
		remoteBase = "https://github.com"
	}
	if err := validRemoteBase(remoteBase); err != nil {
		return nil, err
	}
	if opts.CredentialDir == "" {
		return nil, errors.New("transport: credential directory is required")
	}
	if err := privateDir("credential", opts.CredentialDir); err != nil {
		return nil, err
	}
	var mirrors *gitMirrors
	if opts.MirrorDir != "" {
		var err error
		if mirrors, err = newGitMirrors(opts.MirrorDir); err != nil {
			return nil, err
		}
	}
	return &Transport{
		tokens:        ts,
		gitPath:       gitPath,
		remoteBase:    strings.TrimSuffix(remoteBase, "/"),
		scheme:        "https",
		credentialDir: opts.CredentialDir,
		mirrors:       mirrors,
	}, nil
}

func privateDir(purpose, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("transport: create %s directory: %w", purpose, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("transport: inspect %s directory: %w", purpose, err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("transport: %s directory %s is not a private directory", purpose, dir)
	}
	return nil
}

func validRemoteBase(remoteBase string) error {
	parsed, err := url.Parse(remoteBase)
	if err != nil {
		return errors.New("transport remote base is not a URL")
	}
	switch {
	case parsed.Scheme != "https":
		return errors.New("transport remote base is not https")
	case parsed.User != nil:
		return errors.New("transport remote base carries userinfo credentials")
	case parsed.Host == "":
		return errors.New("transport remote base has no host")
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "":
		return errors.New("transport remote base carries a query or fragment")
	case parsed.Opaque != "":
		return errors.New("transport remote base is not a hierarchical URL")
	}
	return nil
}

func (t *Transport) AuthorizePublisher(p *Publisher) error {
	if p == nil {
		return errors.New("transport: nil publication authority")
	}
	if t.publisher != nil {
		return fmt.Errorf("transport already serves a publication authority: %w", ErrTransportAuthorityClaimed)
	}
	if p.transport != nil {
		return fmt.Errorf("publisher already gates for another transport: %w", ErrTransportAuthorityClaimed)
	}
	t.publisher = p
	p.transport = t
	return nil
}

type Checkout struct {
	dir          string
	baseSHA      string
	baseRef      string
	repo         string
	repositoryID int64
	owner        *Transport
}

func (c Checkout) Dir() string { return c.dir }

func (c Checkout) BaseSHA() string { return c.baseSHA }

func (c Checkout) BaseRef() string { return c.baseRef }

func (c Checkout) Repo() string { return c.repo }

func (c Checkout) RepositoryID() int64 { return c.repositoryID }

const transportRepoIDPath = ".git/freeside-repository-id"

const maxTransportRepoIDBytes = 64

func stampRepoIDBinding(dir string, id int64) error {
	path := filepath.Join(dir, filepath.FromSlash(transportRepoIDPath))
	if err := os.WriteFile(path, []byte(strconv.FormatInt(id, 10)+"\n"), 0o600); err != nil {
		return fmt.Errorf("stamp repository id binding: %w", err)
	}
	return nil
}

func readRepoIDBinding(dir string) (int64, error) {
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(transportRepoIDPath))) //nolint:gosec // daemon-owned checkout path
	if err != nil {
		return 0, fmt.Errorf("checkout %s carries no repository id binding: %w", dir, ErrGitTransport)
	}
	defer f.Close() //nolint:errcheck // read-only handle
	data, err := io.ReadAll(io.LimitReader(f, maxTransportRepoIDBytes+1))
	if err != nil || len(data) > maxTransportRepoIDBytes {
		return 0, fmt.Errorf("checkout %s repository id binding could not be read: %w", dir, ErrGitTransport)
	}
	text := strings.TrimSuffix(string(data), "\n")
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id <= 0 || text != strconv.FormatInt(id, 10) {
		return 0, fmt.Errorf("checkout %s carries a malformed repository id binding: %w", dir, ErrGitTransport)
	}
	return id, nil
}

type PushResult struct {
	Created bool
}

func (t *Transport) FetchBase(ctx context.Context, repo, baseRef, baseSHA, dir string) (Checkout, error) {
	return t.fetchBase(ctx, repo, baseRef, baseSHA, dir, false)
}

func (t *Transport) FetchBaseWorktree(ctx context.Context, repo, baseRef, baseSHA, dir string) (Checkout, error) {
	return t.fetchBase(ctx, repo, baseRef, baseSHA, dir, true)
}

func (t *Transport) RetainWorktree(ctx context.Context, source, dest, commitSHA string) (retainedErr error) {
	if !validCommitSHA(commitSHA) {
		return fmt.Errorf("commit %q is not a full commit SHA", commitSHA)
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return fmt.Errorf("resolve source checkout: %w", err)
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return fmt.Errorf("resolve physical source checkout: %w", err)
	}
	dest, err = filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("resolve retained checkout: %w", err)
	}
	destParent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return fmt.Errorf("resolve physical retained-checkout parent: %w", err)
	}
	dest = filepath.Join(destParent, filepath.Base(dest))
	if within, relErr := filepath.Rel(source, dest); relErr != nil {
		return fmt.Errorf("compare retained checkout paths: %w", relErr)
	} else if within == "." || (within != ".." && !strings.HasPrefix(within, ".."+string(filepath.Separator))) {
		return fmt.Errorf("retained checkout %q is inside source %q: %w", dest, source, ErrGitTransport)
	}
	scratch, err := os.MkdirTemp("", "freeside-transport-")
	if err != nil {
		return fmt.Errorf("create transport scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort scratch cleanup
	r, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return err
	}
	if err := r.pinRepo(ctx, source); err != nil {
		return err
	}
	if err := r.assertPristineConfig(ctx); err != nil {
		return err
	}
	if _, err := validatedMaterializationTree(ctx, r, commitSHA); err != nil {
		return err
	}
	if err := validateRetainedRepository(ctx, source); err != nil {
		return err
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return fmt.Errorf("claim retained checkout: %w", err)
	}
	retained := false
	defer func() {
		if !retained {
			if cleanupErr := os.RemoveAll(dest); retainedErr == nil && cleanupErr != nil {
				retainedErr = fmt.Errorf("clean failed retained checkout: %w", cleanupErr)
			}
		}
	}()
	if err := copyRetainedRepository(ctx, source, dest); err != nil {
		return fmt.Errorf("copy retained checkout: %w", err)
	}
	destRunner, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return err
	}
	if err := destRunner.pinRepo(ctx, dest); err != nil {
		return err
	}
	if err := destRunner.assertPristineConfig(ctx); err != nil {
		return err
	}
	if err := materializeWorktree(ctx, destRunner, dest, commitSHA); err != nil {
		return err
	}
	retained = true
	return nil
}

const (
	maxRetainedRepositoryBytes   = maxMaterializationBytes
	maxRetainedRepositoryEntries = maxMaterializationEntries
)

func validateRetainedRepository(ctx context.Context, source string) error {
	return walkRetainedRepository(ctx, source, nil)
}

func copyRetainedRepository(ctx context.Context, source, dest string) error {
	return walkRetainedRepository(ctx, source, func(
		path, rel string, info os.FileInfo,
	) error {
		target := filepath.Join(dest, ".git", rel)
		if info.IsDir() {
			if err := os.Mkdir(target, info.Mode().Perm()); err != nil {
				return err
			}
			return nil
		}
		return copyRetainedRepositoryFile(ctx, path, target, info)
	})
}

func walkRetainedRepository(
	ctx context.Context,
	source string,
	visit func(path, rel string, info os.FileInfo) error,
) error {
	root := filepath.Join(source, ".git")
	remaining := maxRetainedRepositoryBytes
	entries := 0
	return filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		entries++
		if entries > maxRetainedRepositoryEntries {
			return fmt.Errorf(
				"repository exceeds %d retained entries: %w",
				maxRetainedRepositoryEntries, ErrMaterializationRefused,
			)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("repository carries an irregular entry: %w", ErrMaterializationRefused)
		}
		if info.Mode().IsRegular() {
			if info.Size() < 0 || info.Size() > remaining {
				return fmt.Errorf(
					"repository exceeds %d retained bytes: %w",
					maxRetainedRepositoryBytes, ErrMaterializationRefused,
				)
			}
			remaining -= info.Size()
		}
		if visit == nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return visit(path, rel, info)
	})
}

type retainedRepositoryReader struct {
	ctx context.Context
	r   io.Reader
}

func (r retainedRepositoryReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func copyRetainedRepositoryFile(
	ctx context.Context, source, dest string, expected os.FileInfo,
) (retErr error) {
	in, err := os.Open(source) //nolint:gosec // path is rooted in the validated daemon-owned repository walk
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only handle
	actual, err := in.Stat()
	if err != nil {
		return err
	}
	if !actual.Mode().IsRegular() || actual.Size() != expected.Size() {
		return fmt.Errorf("repository changed during retention: %w", ErrMaterializationRefused)
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, expected.Mode().Perm()) //nolint:gosec // destination is under a fresh daemon-owned checkout
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); retErr == nil && closeErr != nil {
			retErr = closeErr
		}
	}()
	written, err := io.Copy(out, io.LimitReader(
		retainedRepositoryReader{ctx: ctx, r: in}, expected.Size()+1,
	))
	if err != nil {
		return err
	}
	if written != expected.Size() {
		return fmt.Errorf("repository changed during retention: %w", ErrMaterializationRefused)
	}
	return nil
}

func withoutGitIndexFile(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if strings.HasPrefix(e, "GIT_INDEX_FILE=") {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (t *Transport) fetchBase(
	ctx context.Context, repo, baseRef, baseSHA, dir string, withWorktree bool,
) (Checkout, error) {
	ref, err := parseTransportRepo(repo)
	if err != nil {
		return Checkout{}, err
	}
	if err := ValidateBranchName(baseRef); err != nil {
		return Checkout{}, fmt.Errorf("base ref %q: %w", baseRef, err)
	}
	if !validCommitSHA(baseSHA) {
		return Checkout{}, fmt.Errorf("base %q is not a full commit SHA", baseSHA)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return Checkout{}, fmt.Errorf("resolve checkout dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return Checkout{}, fmt.Errorf("create checkout parent: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Checkout{}, fmt.Errorf("claim checkout dir: %w", err)
	}
	materialized := false
	defer func() {
		if !materialized {
			os.RemoveAll(dir) //nolint:errcheck,gosec // best-effort unwedge of a failed materialization this call claimed
		}
	}()
	scratch, err := os.MkdirTemp("", "freeside-transport-")
	if err != nil {
		return Checkout{}, fmt.Errorf("create transport scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort scratch cleanup
	r, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return Checkout{}, err
	}
	if _, _, err := r.run(ctx, nil, "init", "--object-format=sha1", dir); err != nil {
		return Checkout{}, err
	}
	if err := r.pinRepo(ctx, dir); err != nil {
		return Checkout{}, err
	}
	if err := r.assertPristineConfig(ctx); err != nil {
		return Checkout{}, err
	}
	tok, err := t.tokens.Token(ctx, repo)
	if err != nil {
		return Checkout{}, err
	}
	if tok.RepositoryID <= 0 {
		return Checkout{}, fmt.Errorf("trusted binding for %s carries no canonical repository id: %w", repo, ErrGitTransport)
	}
	if t.mirrors == nil {
		err = fetchBaseDirectly(ctx, r, tok, repo, t.repoURL(ref), baseRef)
	} else {
		err = t.fetchBaseThroughMirror(ctx, r, tok, repo, t.repoURL(ref), baseRef, dir)
	}
	if err != nil {
		return Checkout{}, err
	}
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", baseSHA+"^{commit}")
	if err != nil {
		return Checkout{}, fmt.Errorf("base %s is not on remote branch %s: %w: %w", baseSHA, baseRef, ErrRemoteMissingBase, err)
	}
	if got := strings.TrimSpace(string(out)); got != baseSHA {
		return Checkout{}, fmt.Errorf("base %s resolved to %s: %w", baseSHA, got, ErrRemoteMissingBase)
	}
	if _, _, err := r.run(ctx, nil, "merge-base", "--is-ancestor", baseSHA, transportBaseRef); err != nil {
		return Checkout{}, fmt.Errorf("base %s is not reachable from remote branch %s: %w: %w", baseSHA, baseRef, ErrRemoteMissingBase, err)
	}
	if _, _, err := r.run(ctx, nil, "update-ref", transportAnchorRef, baseSHA); err != nil {
		return Checkout{}, err
	}
	if _, _, err := r.run(ctx, nil, "update-ref", "--no-deref", "HEAD", baseSHA); err != nil {
		return Checkout{}, err
	}
	if _, _, err := r.run(ctx, nil, "config", transportRepoKey, repo); err != nil {
		return Checkout{}, err
	}
	if err := stampRepoIDBinding(dir, tok.RepositoryID); err != nil {
		return Checkout{}, err
	}
	if withWorktree {
		if err := materializeWorktree(ctx, r, dir, baseSHA); err != nil {
			return Checkout{}, err
		}
	}
	materialized = true
	return Checkout{dir: dir, baseSHA: baseSHA, baseRef: baseRef, repo: repo, repositoryID: tok.RepositoryID, owner: t}, nil
}

func fetchBaseDirectly(
	ctx context.Context, r *netRunner, tok InstallationToken, repo, url, baseRef string,
) error {
	_, _, err := r.runAuthed(ctx, tok, fetchArgs(url, baseRef)...)
	if err == nil {
		return nil
	}
	head, lsErr := lsRemoteHead(ctx, r, tok, url, "refs/heads/"+baseRef)
	if lsErr == nil && head == "" {
		return fmt.Errorf("remote %s has no branch %s: %w: %w", repo, baseRef, ErrRemoteMissingBase, err)
	}
	return err
}

func (t *Transport) fetchBaseThroughMirror(
	ctx context.Context, r *netRunner, tok InstallationToken, repo, url, baseRef, dir string,
) error {
	tip, err := lsRemoteHead(ctx, r, tok, url, "refs/heads/"+baseRef)
	if err != nil {
		return err
	}
	if tip == "" {
		return fmt.Errorf("remote %s has no branch %s: %w", repo, baseRef, ErrRemoteMissingBase)
	}
	return t.mirrors.repository(tok.RepositoryID).copyBase(ctx, baseFetch{
		checkout: r, checkoutDir: dir, tokens: t.tokens, repo: repo, remoteURL: url, baseRef: baseRef, tip: tip,
	})
}

func (t *Transport) PushHead(ctx context.Context, co Checkout, gh GatedHead) (PushResult, error) {
	return t.pushHead(ctx, co, gh, "")
}

func (t *Transport) UpdateHead(ctx context.Context, co Checkout, update GatedUpdate) (PushResult, error) {
	if !validCommitSHA(update.expectedOldHead) {
		return PushResult{}, ErrUngatedPublication
	}
	return t.pushHead(ctx, co, update.head, update.expectedOldHead)
}

func (t *Transport) pushHead(ctx context.Context, co Checkout, gh GatedHead, expectedOldHead string) (PushResult, error) {
	if !gh.gated {
		return PushResult{}, ErrUngatedPublication
	}
	if t.publisher == nil {
		return PushResult{}, fmt.Errorf(
			"transport has no claimed publication authority: %w", ErrUngatedPublication,
		)
	}
	if gh.issuer != t.publisher || gh.owner != t {
		return PushResult{}, fmt.Errorf(
			"publication gate was issued by a publisher this transport does not serve: %w",
			ErrUngatedPublication,
		)
	}
	repo := gh.repo
	headSHA := gh.headSHA
	ref, err := parseTransportRepo(repo)
	if err != nil {
		return PushResult{}, err
	}
	if co.owner != t {
		return PushResult{}, errors.New("push: checkout was not materialized by this transport instance; run FetchBase on it")
	}
	if repo != co.repo {
		return PushResult{}, fmt.Errorf("identity targets repository %q, checkout was fetched from %q: %w", repo, co.repo, ErrGitTransport)
	}
	if gh.baseRef != co.baseRef {
		return PushResult{}, fmt.Errorf("identity targets base ref %q, checkout was fetched from %q: %w", gh.baseRef, co.baseRef, ErrGitTransport)
	}
	branch := gh.Branch()
	if !validBranchName(branch) {
		return PushResult{}, fmt.Errorf("branch %q is not a valid branch name", branch)
	}
	if !validCommitSHA(headSHA) {
		return PushResult{}, fmt.Errorf("head %q is not a full commit SHA", headSHA)
	}
	if !validCommitSHA(co.baseSHA) {
		return PushResult{}, fmt.Errorf("checkout base %q is not a full commit SHA", co.baseSHA)
	}
	scratch, err := os.MkdirTemp("", "freeside-transport-")
	if err != nil {
		return PushResult{}, fmt.Errorf("create transport scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort scratch cleanup
	r, err := newNetRunner(t.gitPath, scratch, t.credentialDir, t.scheme)
	if err != nil {
		return PushResult{}, err
	}
	if err := r.pinRepo(ctx, co.dir); err != nil {
		return PushResult{}, err
	}
	bound, _, err := r.run(ctx, nil, "config", "--get", transportRepoKey)
	if err != nil {
		return PushResult{}, fmt.Errorf("checkout %s carries no transport repo binding: %w", co.dir, err)
	}
	if got := strings.TrimSpace(string(bound)); got != repo {
		return PushResult{}, fmt.Errorf("checkout is bound to repository %q, push targets %q: %w", got, repo, ErrGitTransport)
	}
	stampedID, err := readRepoIDBinding(co.dir)
	if err != nil {
		return PushResult{}, err
	}
	if stampedID != co.repositoryID {
		return PushResult{}, fmt.Errorf(
			"checkout is stamped with repository id %d, transport fetched it as %d: %w",
			stampedID, co.repositoryID, ErrGitTransport,
		)
	}
	head, _, err := r.run(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return PushResult{}, err
	}
	if got := strings.TrimSpace(string(head)); got != co.baseSHA {
		return PushResult{}, fmt.Errorf("checkout HEAD %s is not the enforced base %s: %w", got, co.baseSHA, ErrGitTransport)
	}
	out, _, err := r.run(ctx, nil, "rev-parse", "--verify", headSHA+"^{commit}")
	if err != nil {
		return PushResult{}, fmt.Errorf("head %s is not a commit in the checkout: %w", headSHA, err)
	}
	if got := strings.TrimSpace(string(out)); got != headSHA {
		return PushResult{}, fmt.Errorf("head %s resolved to %s: %w", headSHA, got, ErrGitTransport)
	}
	if _, _, err := r.run(ctx, nil, "merge-base", "--is-ancestor", co.baseSHA, headSHA); err != nil {
		return PushResult{}, fmt.Errorf("head %s does not descend from the enforced base %s: %w", headSHA, co.baseSHA, err)
	}
	if err := r.assertPristineConfig(ctx); err != nil {
		return PushResult{}, err
	}
	tok, err := t.tokens.Token(ctx, repo)
	if err != nil {
		return PushResult{}, err
	}
	if tok.RepositoryID <= 0 {
		return PushResult{}, fmt.Errorf("trusted binding for %s carries no canonical repository id: %w", repo, ErrGitTransport)
	}
	if co.repositoryID != tok.RepositoryID {
		return PushResult{}, fmt.Errorf(
			"checkout is bound to repository id %d, trusted binding for %q is %d: %w",
			co.repositoryID, repo, tok.RepositoryID, ErrGitTransport,
		)
	}
	url := t.repoURL(ref)
	remoteRef := "refs/heads/" + branch
	remote, err := lsRemoteHead(ctx, r, tok, url, remoteRef)
	if err != nil {
		return PushResult{}, err
	}
	switch remote {
	case "":
		if expectedOldHead != "" {
			return PushResult{}, ErrPublicationConflict
		}
	case headSHA:
		return PushResult{Created: false}, nil
	default:
		if expectedOldHead == "" || remote != expectedOldHead {
			return PushResult{}, fmt.Errorf("branch %s exists at %s, candidate is %s: %w", branch, remote, headSHA, ErrPublicationConflict)
		}
	}
	args := pushArgs(url, headSHA, branch)
	if expectedOldHead != "" {
		args[4] += expectedOldHead
	}
	if _, _, err := r.runAuthed(ctx, tok, args...); err != nil {
		var tge *TransportGitError
		if errors.As(err, &tge) && tge.Refusal == RefusalStaleLease {
			remote, lsErr := lsRemoteHead(ctx, r, tok, url, remoteRef)
			if lsErr != nil {
				return PushResult{}, fmt.Errorf("branch %s: push lease refused and re-observation failed: %w", branch, lsErr)
			}
			if remote == headSHA {
				return PushResult{Created: false}, nil
			}
			return PushResult{}, fmt.Errorf("branch %s changed during push: %w: %w", branch, ErrPublicationConflict, err)
		}
		return PushResult{}, err
	}
	return PushResult{Created: true}, nil
}

func (t *Transport) repoURL(ref repoRef) string {
	return t.remoteBase + "/" + ref.path() + ".git"
}

func fetchArgs(url, baseRef string) []string {
	return []string{"fetch", "--no-tags", url, "refs/heads/" + baseRef + ":" + transportBaseRef}
}

func pushArgs(url, headSHA, branch string) []string {
	remoteRef := "refs/heads/" + branch
	return []string{
		"push", "--atomic", "--porcelain", "--no-follow-tags",
		"--force-with-lease=" + remoteRef + ":",
		url, headSHA + ":" + remoteRef,
	}
}

func lsRemoteHead(ctx context.Context, r *netRunner, tok InstallationToken, url, remoteRef string) (string, error) {
	out, _, err := r.runAuthed(ctx, tok, "ls-remote", url, remoteRef)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == remoteRef {
			if !validCommitSHA(fields[0]) {
				return "", fmt.Errorf("ls-remote returned invalid object name for %s: %w", remoteRef, ErrGitTransport)
			}
			return fields[0], nil
		}
	}
	return "", nil
}

func parseTransportRepo(repo string) (repoRef, error) {
	ref, err := parseRepo(repo)
	if err != nil {
		return repoRef{}, err
	}
	for _, segment := range []string{ref.owner, ref.name} {
		if strings.HasPrefix(segment, "-") || strings.HasPrefix(segment, ".") {
			return repoRef{}, fmt.Errorf("repository %q is not transport-safe", repo)
		}
		for _, c := range segment {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			default:
				return repoRef{}, fmt.Errorf("repository %q is not transport-safe", repo)
			}
		}
	}
	return ref, nil
}

func ValidateRepository(repo string) error {
	_, err := parseTransportRepo(repo)
	return err
}

func validCommitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func ValidateCommitSHA(sha string) error {
	if !validCommitSHA(sha) {
		return errors.New("not a full lowercase commit SHA")
	}
	return nil
}

func validBranchName(name string) bool { return publicationrecord.ValidBranchName(name) }

func ValidateBranchName(name string) error {
	if !validBranchName(name) {
		return errors.New("not a valid branch name")
	}
	return nil
}
