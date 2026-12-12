package publish

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func newMirroredRemote(t *testing.T) *localRemote {
	t.Helper()
	remote := newLocalRemote(t)
	mirrors, err := newGitMirrors(filepath.Join(t.TempDir(), "state dir", "git-mirrors"))
	if err != nil {
		t.Fatal(err)
	}
	remote.transport.mirrors = mirrors
	return remote
}

func (r *localRemote) mirrorPath() string {
	return r.transport.mirrors.repository(stubRepositoryID).dir
}

func (r *localRemote) rewriteMain(t *testing.T) (dropped, tip string) {
	t.Helper()
	dropped = r.commitOn(t, "main", "dropped.txt", "dropped\n")
	r.fetchBase(t, dropped)
	gitOut(t, r.work, "reset", "--hard", r.baseSHA)
	gitOut(t, r.work, "push", "--force", r.bare, "main:main")
	return dropped, r.commitOn(t, "main", "kept.txt", "kept\n")
}

func holdsCommit(t *testing.T, gitDir, sha string) bool {
	t.Helper()
	objects := gitOut(t, gitDir, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	return strings.Contains(objects, sha)
}

func packFiles(t *testing.T, checkout string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(checkout, ".git", "objects", "pack"))
	if err != nil {
		t.Fatal(err)
	}
	var packs []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".pack" {
			packs = append(packs, filepath.Join(checkout, ".git", "objects", "pack", entry.Name()))
		}
	}
	return packs
}

type gitCallLog struct{ path string }

func logGitCalls(t *testing.T, remote *localRemote, before string) gitCallLog {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls := gitCallLog{path: filepath.Join(dir, "calls")}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls.path + "'\n" + before + "exec '" + real + "' \"$@\"\n"
	wrapper := filepath.Join(dir, "git")
	execfixture.Write(t, wrapper, []byte(script), 0o700)
	remote.transport.gitPath = wrapper
	return calls
}

func (c gitCallLog) remoteFetches(t *testing.T, remote *localRemote) int {
	t.Helper()
	logged, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, call := range strings.Split(string(logged), "\n") {
		if strings.Contains(call, " fetch ") && strings.Contains(call, " "+remote.transport.remoteBase+"/") {
			count++
		}
	}
	return count
}

func TestUnchangedBaseIsCheckedOutWithoutFetchingFromTheRemote(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	calls := logGitCalls(t, remote, "")
	remote.fetchBase(t, remote.baseSHA)
	first := calls.remoteFetches(t, remote)
	remote.fetchBase(t, remote.baseSHA)
	if total := calls.remoteFetches(t, remote); first != 1 || total != first {
		t.Errorf("remote fetches = %d after one checkout, %d after two; want 1 and 1", first, total)
	}
}

func TestMirroredCheckoutMatchesADirectFetch(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	direct := *remote.transport
	direct.mirrors = nil
	checkouts := make([]string, 2)
	for i, transport := range []*Transport{remote.transport, &direct} {
		checkouts[i] = checkoutDir(t)
		if _, err := transport.FetchBaseWorktree(t.Context(), remote.repo, "main", remote.baseSHA, checkouts[i]); err != nil {
			t.Fatal(err)
		}
	}
	describe := func(dir string) string {
		stamp, err := os.ReadFile(filepath.Join(dir, ".git", "freeside-repository-id")) //nolint:gosec // G304: test-owned checkout
		if err != nil {
			t.Fatal(err)
		}
		head, err := os.ReadFile(filepath.Join(dir, ".git", "HEAD")) //nolint:gosec // G304: test-owned checkout
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join([]string{
			string(head), gitOut(t, dir, "for-each-ref"), gitOut(t, dir, "config", "--local", "--list"),
			string(stamp), gitOut(t, dir, "status", "--porcelain", "--ignored"), gitOut(t, dir, "ls-files", "--stage"),
		}, "\n--\n")
	}
	if mirrored, fetched := describe(checkouts[0]), describe(checkouts[1]); mirrored != fetched {
		t.Errorf("mirrored checkout:\n%s\ndirect checkout:\n%s", mirrored, fetched)
	}
}

func TestMirrorFollowsAnAdvancedBase(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	remote.transport.mirrors.packLimit = 1
	remote.fetchBase(t, remote.baseSHA)
	interrupted := filepath.Join(remote.mirrorPath(), ".git", "objects", "pack", "tmp_pack_interrupted")
	if err := os.WriteFile(interrupted, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	head := remote.commitOn(t, "feat/pr", "pr.txt", "pr\n")
	advanced := remote.commitOn(t, "main", "main.txt", "main\n")

	co := mergeFixtureCheckout(t, remote, head, remote.baseSHA)
	if _, err := remote.transport.ProspectiveMergeOnto(t.Context(), co, advanced, head); err != nil {
		t.Errorf("merge onto the advanced base from a filled mirror: %v", err)
	}
	if at := gitOut(t, remote.fetchBase(t, advanced).Dir(), "rev-parse", "HEAD"); at != advanced {
		t.Errorf("HEAD = %s, want the advanced base %s", at, advanced)
	}
	if _, err := os.Stat(interrupted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("interrupted download after an update = %v, want it cleared", err)
	}
	if packs := packFiles(t, remote.mirrorPath()); len(packs) != 1 {
		t.Errorf("mirror holds %d packs past its limit of 1", len(packs))
	}
}

func TestFilledMirrorRefusesABaseTheBranchDoesNotHold(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	side := remote.commitOn(t, "side", "side.txt", "side\n")
	gitOut(t, remote.work, "checkout", "main")
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "side", side, checkoutDir(t)); err != nil {
		t.Fatal(err)
	}
	dropped, _ := remote.rewriteMain(t)
	refuse := func(name, baseRef, baseSHA string) {
		t.Helper()
		if _, err := remote.transport.FetchBase(t.Context(), remote.repo, baseRef, baseSHA, checkoutDir(t)); !errors.Is(err, ErrRemoteMissingBase) {
			t.Errorf("%s: error = %v, want ErrRemoteMissingBase", name, err)
		}
	}
	refuse("absent commit", "main", strings.Repeat("deadbeef", 5))
	refuse("commit on another branch", "main", side)
	refuse("commit a rewrite dropped", "main", dropped)
	gitOut(t, remote.bare, "update-ref", "-d", "refs/heads/side")
	refuse("deleted branch", "side", side)
}

func TestMirroredCheckoutSharesNothingWithTheMirror(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	side := remote.commitOn(t, "side", "side.txt", "side\n")
	gitOut(t, remote.work, "checkout", "main")
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "side", side, checkoutDir(t)); err != nil {
		t.Fatal(err)
	}
	dropped, tip := remote.rewriteMain(t)
	co := remote.fetchBase(t, tip)

	for _, foreign := range []string{side, dropped} {
		if !holdsCommit(t, remote.mirrorPath(), foreign) {
			t.Errorf("the mirror lost %s, so its absence from the checkout proves nothing", foreign)
		}
		if holdsCommit(t, co.Dir(), foreign) {
			t.Errorf("checkout holds %s, which its base branch does not reach", foreign)
		}
	}
	err := filepath.WalkDir(co.Dir(), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path) //nolint:gosec // G304,G122: test-owned checkout
		if err != nil {
			return err
		}
		if strings.Contains(string(content), "git-mirrors") {
			t.Errorf("checkout file %s names the mirror", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return filepath.WalkDir(remote.mirrorPath(), func(source string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			held, err := entry.Info()
			if err == nil && os.SameFile(info, held) {
				t.Errorf("checkout file %s is the mirror's %s", path, source)
			}
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(co.Dir(), ".git", "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("checkout alternates = %v, want none", err)
	}
}

func TestDamagedMirrorIsRebuilt(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(t *testing.T, remote *localRemote){
		"corrupt pack": func(t *testing.T, remote *localRemote) {
			for _, pack := range packFiles(t, remote.mirrorPath()) {
				if err := os.Chmod(pack, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(pack, 20); err != nil {
					t.Fatal(err)
				}
			}
		},
		"interrupted update": func(t *testing.T, remote *localRemote) {
			lock := filepath.Join(remote.mirrorPath(), ".git", filepath.FromSlash(mirrorRef("main"))+".lock")
			if err := os.WriteFile(lock, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			remote.commitOn(t, "main", "next.txt", "next\n")
		},
		"interrupted swap": func(t *testing.T, remote *localRemote) {
			if err := os.Rename(remote.mirrorPath(), remote.mirrorPath()+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(remote.mirrorPath()+".new", ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"another repository's mirror": func(t *testing.T, remote *localRemote) {
			if err := stampRepoIDBinding(remote.mirrorPath(), stubRepositoryID+1); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := newMirroredRemote(t)
			remote.fetchBase(t, remote.baseSHA)
			damage(t, remote)
			remote.fetchBase(t, remote.baseSHA)
			entries, err := os.ReadDir(remote.transport.mirrors.dir)
			if err != nil || len(entries) != 1 {
				t.Errorf("mirror directory after the rebuild = %v, %v; want only the mirror", entries, err)
			}
			if id, err := readRepoIDBinding(remote.mirrorPath()); err != nil || id != stubRepositoryID {
				t.Errorf("rebuilt mirror is stamped %d, %v; want %d", id, err, stubRepositoryID)
			}
			calls := logGitCalls(t, remote, "")
			remote.fetchBase(t, remote.baseSHA)
			if fetches := calls.remoteFetches(t, remote); fetches != 0 {
				t.Errorf("checkout after the rebuild ran %d remote fetches, want 0", fetches)
			}
		})
	}
}

func TestFailedDownloadKeepsTheMirror(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	remote.fetchBase(t, remote.baseSHA)
	kept := packFiles(t, remote.mirrorPath())
	advanced := remote.commitOn(t, "main", "next.txt", "next\n")

	logGitCalls(t, remote, "case \"$*\" in *' fetch '*' "+remote.transport.remoteBase+"/'*) exit 128;; esac\n")
	_, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", advanced, checkoutDir(t))
	var gitErr *TransportGitError
	if !errors.As(err, &gitErr) || errors.Is(err, ErrRemoteMissingBase) {
		t.Errorf("failed download = %v, want a transport failure that says nothing about the base", err)
	}
	unreachable := *remote.transport
	unreachable.remoteBase += "-gone"
	if _, err := unreachable.FetchBase(t.Context(), remote.repo, "main", advanced, checkoutDir(t)); err == nil || errors.Is(err, ErrRemoteMissingBase) {
		t.Errorf("unreachable remote = %v, want a transport failure that says nothing about the base", err)
	}
	if now := packFiles(t, remote.mirrorPath()); strings.Join(now, "\n") != strings.Join(kept, "\n") {
		t.Errorf("mirror packs = %v, want the ones it held before the outage, %v", now, kept)
	}
	if entries, err := os.ReadDir(remote.transport.mirrors.dir); err != nil || len(entries) != 1 {
		t.Errorf("mirror directory after the outage = %v, %v; want only the mirror", entries, err)
	}
}

func TestConcurrentCheckoutsShareOneDownload(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	calls := logGitCalls(t, remote, "")
	checkOutTogether := func(baseSHA string) {
		var checkouts sync.WaitGroup
		for range 6 {
			dir := checkoutDir(t)
			checkouts.Go(func() {
				if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", baseSHA, dir); err != nil {
					t.Errorf("concurrent FetchBase: %v", err)
				}
			})
		}
		checkouts.Wait()
	}
	checkOutTogether(remote.baseSHA)
	if fetches := calls.remoteFetches(t, remote); fetches != 1 {
		t.Errorf("six checkouts filling the mirror ran %d remote fetches, want 1", fetches)
	}
	checkOutTogether(remote.commitOn(t, "main", "next.txt", "next\n"))
	if fetches := calls.remoteFetches(t, remote); fetches != 2 {
		t.Errorf("six checkouts of an advanced base brought the remote fetches to %d, want 2", fetches)
	}
}

func TestMirroredTipIsServedDuringAnotherDownload(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	side := remote.commitOn(t, "side", "side.txt", "side\n")
	remote.fetchBase(t, remote.baseSHA)

	signals := t.TempDir()
	started, release := filepath.Join(signals, "started"), filepath.Join(signals, "release")
	logGitCalls(t, remote, "case \"$*\" in *' fetch '*+refs/heads/side:*) : > '"+started+"'; for _ in $(seq 600); do [ -e '"+release+"' ] && break; sleep 0.05; done;; esac\n")
	sideDir := checkoutDir(t)
	downloaded := make(chan error, 1)
	go func() {
		_, err := remote.transport.FetchBase(t.Context(), remote.repo, "side", side, sideDir)
		downloaded <- err
	}()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-downloaded:
			t.Fatalf("download ended before it blocked: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	remote.fetchBase(t, remote.baseSHA)
	select {
	case err := <-downloaded:
		t.Errorf("download ended while it was blocked: %v", err)
	default:
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-downloaded; err != nil {
		t.Errorf("released download: %v", err)
	}
}

type rebindingTokenSource struct{ asked int64 }

func (s *rebindingTokenSource) Token(context.Context, string) (InstallationToken, error) {
	tok := stubToken()
	tok.RepositoryID += s.asked
	s.asked++
	return tok, nil
}

func TestMirrorDownloadUsesAFreshTokenForTheSameRepository(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	calls := logGitCalls(t, remote, "")
	remote.transport.tokens = &rebindingTokenSource{}
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t)); !errors.Is(err, ErrGitTransport) {
		t.Errorf("download under a token rebound since the tip query = %v, want ErrGitTransport", err)
	}
	if fetches := calls.remoteFetches(t, remote); fetches != 0 {
		t.Errorf("rebound repository was fetched %d times into the old one's mirror", fetches)
	}
}

func TestLocalMirrorFailureIsNotARefusedCredential(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	logGitCalls(t, remote, "case \"$*\" in *:"+transportBaseRef+") echo 'fatal: Permission denied' >&2; exit 128;; esac\n")
	_, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	var gitErr *TransportGitError
	if !errors.As(err, &gitErr) || gitErr.Refusal != RefusalUnknown {
		t.Errorf("unreadable mirror reads as %v, want a git failure with refusal %q", err, RefusalUnknown)
	}
}
