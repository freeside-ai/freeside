package publish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	maxMirrorPacks     = 50
	mirrorStallSeconds = "120"
)

type gitMirrors struct {
	dir          string
	packLimit    int
	mu           sync.Mutex
	repositories map[int64]*gitMirror
}

type gitMirror struct {
	dir          string
	repositoryID int64
	packLimit    int
	downloading  chan struct{}
	inUse        sync.RWMutex
	generation   int
}

type baseFetch struct {
	checkout    *netRunner
	checkoutDir string
	tokens      TokenSource
	repo        string
	remoteURL   string
	baseRef     string
	tip         string
}

func newGitMirrors(dir string) (*gitMirrors, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("transport: resolve mirror directory: %w", err)
	}
	if err := privateDir("mirror", dir); err != nil {
		return nil, err
	}
	return &gitMirrors{
		dir: dir, packLimit: maxMirrorPacks, repositories: make(map[int64]*gitMirror),
	}, nil
}

func (m *gitMirrors) repository(id int64) *gitMirror {
	m.mu.Lock()
	defer m.mu.Unlock()
	mirror, ok := m.repositories[id]
	if !ok {
		mirror = &gitMirror{
			dir:          filepath.Join(m.dir, strconv.FormatInt(id, 10)),
			repositoryID: id,
			packLimit:    m.packLimit,
			downloading:  make(chan struct{}, 1),
		}
		m.repositories[id] = mirror
	}
	return mirror
}

func (m *gitMirror) copyBase(ctx context.Context, f baseFetch) error {
	generation := m.currentGeneration()
	err := m.serve(ctx, f)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if err := m.rebuildSince(ctx, f, generation); err != nil {
		return err
	}
	return m.serve(ctx, f)
}

func (m *gitMirror) serve(ctx context.Context, f baseFetch) error {
	current, err := m.holdsTip(ctx, f)
	if err != nil {
		return err
	}
	if !current {
		if err := m.update(ctx, f); err != nil {
			return err
		}
	}
	return m.copyOut(ctx, f)
}

func (m *gitMirror) currentGeneration() int {
	m.inUse.RLock()
	defer m.inUse.RUnlock()
	return m.generation
}

func (m *gitMirror) holdsTip(ctx context.Context, f baseFetch) (bool, error) {
	m.inUse.RLock()
	defer m.inUse.RUnlock()
	r, err := m.open(ctx, f)
	if err != nil {
		return false, err
	}
	return mirrorHoldsTip(ctx, r, f)
}

func (m *gitMirror) update(ctx context.Context, f baseFetch) error {
	if err := m.startDownload(ctx); err != nil {
		return err
	}
	defer m.endDownload()
	r, err := m.open(ctx, f)
	if err != nil {
		return err
	}
	if current, err := mirrorHoldsTip(ctx, r, f); err != nil || current {
		return err
	}
	if _, _, err := r.run(ctx, nil, mirrorClearInterruptedArgs()...); err != nil {
		return mirrorFailure("clear interrupted downloads from", err)
	}
	if err := m.fetchRemote(ctx, r, f); err != nil {
		return err
	}
	return m.repackFragments(ctx, r)
}

func (m *gitMirror) fetchRemote(ctx context.Context, r *netRunner, f baseFetch) error {
	unexpired, err := f.tokens.Token(ctx, f.repo)
	if err != nil {
		return err
	}
	if unexpired.RepositoryID != m.repositoryID {
		return fmt.Errorf("trusted binding for %s moved from repository id %d to %d during the checkout: %w",
			f.repo, m.repositoryID, unexpired.RepositoryID, ErrGitTransport)
	}
	_, _, err = r.runAuthed(ctx, unexpired, mirrorFetchArgs(f.remoteURL, f.baseRef)...)
	return err
}

func (m *gitMirror) copyOut(ctx context.Context, f baseFetch) error {
	r, err := newNetRunner(f.checkout.gitPath, f.checkout.dir, "", "file")
	if err != nil {
		return mirrorFailure("copy", err)
	}
	if err := r.pinRepo(ctx, f.checkoutDir); err != nil {
		return mirrorFailure("copy", err)
	}
	m.inUse.RLock()
	defer m.inUse.RUnlock()
	if _, _, err := r.run(ctx, nil, mirrorCopyArgs(m.dir, f.baseRef)...); err != nil {
		return mirrorFailure("copy", err)
	}
	return nil
}

func (m *gitMirror) rebuildSince(ctx context.Context, f baseFetch, generation int) error {
	if err := m.startDownload(ctx); err != nil {
		return err
	}
	defer m.endDownload()
	if m.currentGeneration() != generation {
		return nil
	}
	building, retired := m.dir+".new", m.dir+".old"
	for _, leftover := range []string{building, retired} {
		if err := os.RemoveAll(leftover); err != nil {
			return mirrorFailure("rebuild", err)
		}
	}
	defer os.RemoveAll(building) //nolint:errcheck // the next rebuild must clear it before it starts
	if err := m.download(ctx, f, building); err != nil {
		return err
	}
	if err := m.swapIn(building, retired); err != nil {
		return mirrorFailure("rebuild", err)
	}
	_ = os.RemoveAll(retired)
	return nil
}

func (m *gitMirror) download(ctx context.Context, f baseFetch, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return mirrorFailure("rebuild", err)
	}
	r, err := newNetRunner(f.checkout.gitPath, f.checkout.dir, f.checkout.credentialDir, f.checkout.scheme)
	if err != nil {
		return mirrorFailure("rebuild", err)
	}
	if _, _, err := r.run(ctx, nil, "init", "--bare", "--object-format=sha1", filepath.Join(dir, ".git")); err != nil {
		return mirrorFailure("rebuild", err)
	}
	if err := r.pinRepo(ctx, dir); err != nil {
		return mirrorFailure("rebuild", err)
	}
	if err := stampRepoIDBinding(dir, m.repositoryID); err != nil {
		return mirrorFailure("rebuild", err)
	}
	return m.fetchRemote(ctx, r, f)
}

func (m *gitMirror) swapIn(built, retired string) error {
	m.inUse.Lock()
	defer m.inUse.Unlock()
	if err := os.Rename(m.dir, retired); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(built, m.dir); err != nil {
		if restoreErr := os.Rename(retired, m.dir); restoreErr != nil && !errors.Is(restoreErr, os.ErrNotExist) {
			return errors.Join(err, restoreErr)
		}
		return err
	}
	m.generation++
	return nil
}

func (m *gitMirror) repackFragments(ctx context.Context, r *netRunner) error {
	entries, err := os.ReadDir(filepath.Join(m.dir, ".git", "objects", "pack"))
	if err != nil {
		return mirrorFailure("repack", err)
	}
	packs := 0
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".pack" {
			packs++
		}
	}
	if packs <= m.packLimit {
		return nil
	}
	m.inUse.Lock()
	defer m.inUse.Unlock()
	if _, _, err := r.run(ctx, nil, mirrorRepackArgs()...); err != nil {
		return mirrorFailure("repack", err)
	}
	return nil
}

func (m *gitMirror) startDownload(ctx context.Context) error {
	select {
	case m.downloading <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the git mirror's download: %w", ctx.Err())
	}
}

func (m *gitMirror) endDownload() { <-m.downloading }

func (m *gitMirror) open(ctx context.Context, f baseFetch) (*netRunner, error) {
	info, err := os.Lstat(m.dir)
	if err != nil {
		return nil, mirrorFailure("open", err)
	}
	if !info.IsDir() {
		return nil, mirrorFailure("open", fmt.Errorf("%s is not a directory", m.dir))
	}
	stamped, err := readRepoIDBinding(m.dir)
	if err != nil {
		return nil, mirrorFailure("open", err)
	}
	if stamped != m.repositoryID {
		return nil, mirrorFailure("open", fmt.Errorf(
			"mirror of repository id %d is stamped with %d", m.repositoryID, stamped))
	}
	r, err := newNetRunner(f.checkout.gitPath, f.checkout.dir, f.checkout.credentialDir, f.checkout.scheme)
	if err != nil {
		return nil, mirrorFailure("open", err)
	}
	if err := r.pinRepo(ctx, m.dir); err != nil {
		return nil, mirrorFailure("open", err)
	}
	if err := r.assertPristineConfig(ctx); err != nil {
		return nil, mirrorFailure("open", err)
	}
	return r, nil
}

func mirrorHoldsTip(ctx context.Context, r *netRunner, f baseFetch) (bool, error) {
	out, _, err := r.run(ctx, nil, "for-each-ref", "--format=%(objectname)", mirrorRef(f.baseRef))
	if err != nil {
		return false, mirrorFailure("read", err)
	}
	return strings.TrimSpace(string(out)) == f.tip, nil
}

func mirrorFailure(step string, err error) error {
	return &TransportGitError{
		Args: []string{"mirror", step}, ExitCode: -1, Refusal: RefusalUnknown, Err: err,
	}
}

func mirrorRef(baseRef string) string {
	sum := sha256.Sum256([]byte(baseRef))
	return "refs/freeside/mirror/" + hex.EncodeToString(sum[:])
}

func mirrorFetchArgs(remoteURL, baseRef string) []string {
	return []string{
		"-c", "fetch.unpackLimit=1",
		"-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime=" + mirrorStallSeconds,
		"fetch", "--no-tags", "--no-write-fetch-head",
		remoteURL, "+refs/heads/" + baseRef + ":" + mirrorRef(baseRef),
	}
}

func mirrorCopyArgs(mirrorDir, baseRef string) []string {
	source := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(mirrorDir, ".git"))}
	return []string{
		"fetch", "--no-tags", "--no-write-fetch-head",
		source.String(), mirrorRef(baseRef) + ":" + transportBaseRef,
	}
}

func mirrorClearInterruptedArgs() []string { return []string{"prune"} }

func mirrorRepackArgs() []string { return []string{"repack", "-a", "-d", "-q"} }
