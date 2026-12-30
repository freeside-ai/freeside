package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

type staticTokenSource struct{ tok InstallationToken }

func (s staticTokenSource) Token(context.Context, string) (InstallationToken, error) {
	return s.tok, nil
}

func TestTransportArgvGolden(t *testing.T) {
	t.Parallel()
	fixture := struct {
		HardenedConfig []string `json:"hardened_config"`
		Fetch          []string `json:"fetch"`
		Push           []string `json:"push"`
		DeleteBranch   []string `json:"delete_branch"`
		FetchHead      []string `json:"fetch_head"`
		MergeTree      []string `json:"merge_tree"`
		FetchPullHead  []string `json:"fetch_pull_head"`
		FetchReviewed  []string `json:"fetch_reviewed_head"`
		RangeDiff      []string `json:"range_diff"`
		FirstParents   []string `json:"first_parents"`
		FirstParent    []string `json:"first_parent"`
		MergeBases     []string `json:"merge_bases"`
		Series         []string `json:"series"`
		SeriesMerges   []string `json:"series_merges"`
		CommitObject   []string `json:"commit_object"`
		RawTreeDiff    []string `json:"raw_tree_diff"`
		MirrorFetch    []string `json:"mirror_fetch"`
		MirrorCopy     []string `json:"mirror_copy"`
		MirrorClear    []string `json:"mirror_clear_interrupted"`
		MirrorRepack   []string `json:"mirror_repack"`
	}{
		HardenedConfig: transportConfig("https"),
		Fetch:          fetchArgs("https://github.com/freeasinbird/example.git", "main"),
		Push: pushArgs(
			"https://github.com/freeasinbird/example.git",
			"0123456789abcdef0123456789abcdef01234567",
			"feat/meaningful-task",
		),
		DeleteBranch: deleteArgs(
			"https://github.com/freeasinbird/example.git",
			"refs/heads/feat/meaningful-task",
			"0123456789abcdef0123456789abcdef01234567",
		),
		FetchHead: fetchHeadArgs("https://github.com/freeasinbird/example.git", "feat/meaningful-task"),
		MergeTree: mergeTreeArgs(
			"89abcdef0123456789abcdef0123456789abcdef",
			"0123456789abcdef0123456789abcdef01234567",
		),
		FetchPullHead: fetchPullHeadArgs("https://github.com/freeasinbird/example.git", 450),
		FetchReviewed: fetchReviewedHeadArgs(
			"https://github.com/freeasinbird/example.git", "0123456789abcdef0123456789abcdef01234567",
		),
		RangeDiff: rangeDiffArgs(
			"fedcba9876543210fedcba9876543210fedcba98",
			"0123456789abcdef0123456789abcdef01234567",
			"89abcdef0123456789abcdef0123456789abcdef",
			"76543210fedcba9876543210fedcba9876543210",
		),
		FirstParents: firstParentsArgs(
			"89abcdef0123456789abcdef0123456789abcdef",
			"76543210fedcba9876543210fedcba9876543210",
		),
		FirstParent: firstParentArgs("76543210fedcba9876543210fedcba9876543210"),
		MergeBases: mergeBasesArgs(
			"89abcdef0123456789abcdef0123456789abcdef",
			"0123456789abcdef0123456789abcdef01234567",
		),
		Series: seriesArgs(
			"89abcdef0123456789abcdef0123456789abcdef",
			"76543210fedcba9876543210fedcba9876543210",
		),
		SeriesMerges: seriesMergesArgs(
			"89abcdef0123456789abcdef0123456789abcdef",
			"76543210fedcba9876543210fedcba9876543210",
		),
		CommitObject: commitObjectArgs("76543210fedcba9876543210fedcba9876543210"),
		RawTreeDiff:  rawTreeDiffArgs("76543210fedcba9876543210fedcba9876543210"),
		MirrorFetch:  mirrorFetchArgs("https://github.com/freeasinbird/example.git", "main"),
		MirrorCopy:   mirrorCopyArgs("/state dir/git-mirrors/42", "main"),
		MirrorClear:  mirrorClearInterruptedArgs(),
		MirrorRepack: mirrorRepackArgs(),
	}
	b, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "transport-argv", append(b, '\n'))
}

func TestNewTransportValidates(t *testing.T) {
	t.Parallel()
	if _, err := NewTransport(nil, TransportOptions{}); err == nil {
		t.Error("nil token source accepted")
	}
	if _, err := NewTransport(staticTokenSource{}, TransportOptions{RemoteBase: "http://github.com"}); err == nil {
		t.Error("non-https remote base accepted")
	}
	if _, err := NewTransport(staticTokenSource{}, TransportOptions{RemoteBase: "file:///tmp/x"}); err == nil {
		t.Error("file remote base accepted by the production constructor")
	}
	if _, err := NewTransport(staticTokenSource{}, TransportOptions{}); err == nil {
		t.Error("missing credential directory accepted")
	}
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o750); err != nil { //nolint:gosec // G302: the shared directory the constructor must refuse
		t.Fatal(err)
	}
	if _, err := NewTransport(staticTokenSource{}, TransportOptions{CredentialDir: shared}); err == nil {
		t.Error("credential directory another user can enter accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewTransport(staticTokenSource{}, TransportOptions{CredentialDir: link}); err == nil {
		t.Error("linked credential directory accepted")
	}
	if _, err := NewTransport(staticTokenSource{}, TransportOptions{CredentialDir: t.TempDir(), MirrorDir: shared}); err == nil {
		t.Error("mirror directory another user can enter accepted")
	}
	dir := filepath.Join(t.TempDir(), "state", "git-credentials")
	tr, err := NewTransport(staticTokenSource{}, TransportOptions{CredentialDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if tr.remoteBase != "https://github.com" || tr.gitPath != "git" || tr.scheme != "https" || tr.credentialDir != dir {
		t.Errorf("defaults = %q %q %q %q", tr.remoteBase, tr.gitPath, tr.scheme, tr.credentialDir)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("created credential directory = %v, %v; want mode 0700", info, err)
	}
}

func TestValidRemoteBase(t *testing.T) {
	t.Parallel()
	for _, base := range []string{
		"https://github.com",
		"https://github.com/",
		"https://ghe.example.test:8443",
		"https://ghe.example.test/prefix",
	} {
		if err := validRemoteBase(base); err != nil {
			t.Errorf("validRemoteBase(%q) = %v, want nil", base, err)
		}
	}
	for _, base := range []string{
		"",
		"github.com",
		"http://github.com",
		"HTTP://github.com",
		"ssh://git@github.com",
		"file:///tmp/x",
		"git://github.com",
		"https://",
		"https:///path",
		"https:github.com",
		"https://user@github.com",
		"https://user:password@github.com",
		"https://:password@github.com",
		"https://user:password@github.com/",
		"https://github.com?a=b",
		"https://github.com/?",
		"https://github.com#frag",
		"https://git\nhub.com",
	} {
		if err := validRemoteBase(base); err == nil {
			t.Errorf("validRemoteBase(%q) accepted", base)
		}
	}
}

func TestRemoteBaseRefusalNeverLeaksCredentials(t *testing.T) {
	t.Parallel()
	const secret = "hunter2supersecret"
	positions := map[string]string{
		"userinfo password": "SCHEME://user:" + secret + "@HOST/p",
		"userinfo user":     "SCHEME://" + secret + "@HOST/p",
		"host":              "SCHEME://" + secret + ".HOST/p",
		"port-ish":          "SCHEME://HOST:" + secret + "/p",
		"path":              "SCHEME://HOST/" + secret,
		"query":             "SCHEME://HOST/p?token=" + secret,
		"fragment":          "SCHEME://HOST/p#" + secret,
		"opaque":            "SCHEME:" + secret + "@HOST",
		"unparseable":       "SCHEME://HOST/p%zz?token=" + secret,
		"control character": "SCHEME://HOST/p\n" + secret,
	}
	variants := map[string]struct{ scheme, host string }{
		"https":      {"https", "github.com"},
		"http":       {"http", "github.com"},
		"ssh":        {"ssh", "github.com"},
		"empty host": {"https", ""},
	}
	for pos, template := range positions {
		for variant, v := range variants {
			base := strings.NewReplacer("SCHEME", v.scheme, "HOST", v.host).Replace(template)
			if err := validRemoteBase(base); err == nil {
				continue
			}
			t.Run(pos+"/"+variant, func(t *testing.T) {
				err := validRemoteBase(base)
				rendered := fmt.Sprintf("%v|%s|%q|%+v", err, err, err, err)
				if strings.Contains(rendered, secret) {
					t.Errorf("refusal leaked the credential: %s", rendered)
				}
				_, cErr := NewTransport(staticTokenSource{}, TransportOptions{RemoteBase: base})
				if cErr == nil {
					t.Fatal("NewTransport accepted a base validRemoteBase rejected")
				}
				if strings.Contains(fmt.Sprintf("%v|%+v", cErr, cErr), secret) {
					t.Errorf("NewTransport refusal leaked the credential: %v", cErr)
				}
			})
		}
	}
}

func TestValidBranchName(t *testing.T) {
	t.Parallel()
	valid := []string{
		"main", "freeside/publish/0123abcd", "release-1.2", "a_b", "x.y/z",
	}
	for _, name := range valid {
		if !validBranchName(name) {
			t.Errorf("validBranchName(%q) = false, want true", name)
		}
		if err := ValidateBranchName(name); err != nil {
			t.Errorf("ValidateBranchName(%q) = %v, want nil", name, err)
		}
	}
	invalid := []string{
		"",
		"-flag",
		".hidden",
		"/abs",
		"trail/",
		"trail.",
		"a.lock",
		"a..b",
		"a//b",
		"a@{1}",
		"a:b",
		"a b",
		"a\tb",
		"a\nb",
		"a*b", "a?b", "a[b", "a\\b", "a~b", "a^b",
		string(make([]byte, 256)),
	}
	for _, name := range invalid {
		if validBranchName(name) {
			t.Errorf("validBranchName(%q) = true, want false", name)
		}
		if err := ValidateBranchName(name); err == nil {
			t.Errorf("ValidateBranchName(%q) accepted", name)
		}
	}
}

func TestValidCommitSHA(t *testing.T) {
	t.Parallel()
	if !validCommitSHA("0123456789abcdef0123456789abcdef01234567") {
		t.Error("full lowercase sha rejected")
	}
	for _, s := range []string{
		"",
		"0123456789abcdef0123456789abcdef0123456",
		"0123456789abcdef0123456789abcdef012345678",
		"0123456789ABCDEF0123456789ABCDEF01234567",
		"0123456789abcdef0123456789abcdef0123456g",
		"main", "HEAD",
	} {
		if validCommitSHA(s) {
			t.Errorf("validCommitSHA(%q) = true, want false", s)
		}
	}
}

func TestParseTransportRepo(t *testing.T) {
	t.Parallel()
	if _, err := parseTransportRepo("freeasinbird/gh-imgup"); err != nil {
		t.Errorf("plain owner/name rejected: %v", err)
	}
	if _, err := parseTransportRepo("owner/repo.name_1-x"); err != nil {
		t.Errorf("dotted/underscored name rejected: %v", err)
	}
	for _, repo := range []string{
		"", "owner", "owner/", "/name", "owner/name/extra",
		"-owner/name", "owner/-name",
		".owner/name", "owner/.name",
		"owner/na me", "owner/na:me", "owner/na\tme", "owner/naïve",
	} {
		if _, err := parseTransportRepo(repo); err == nil {
			t.Errorf("parseTransportRepo(%q) accepted", repo)
		}
	}
}

func TestValidateRepository(t *testing.T) {
	t.Parallel()
	if err := ValidateRepository("freeasinbird/gh-imgup"); err != nil {
		t.Fatalf("ValidateRepository(valid) = %v", err)
	}
	for _, repo := range []string{"owner/name/extra", "owner/.repo", "-owner/repo"} {
		if err := ValidateRepository(repo); err == nil {
			t.Errorf("ValidateRepository(%q) accepted", repo)
		}
	}
}

func TestValidateCommitSHA(t *testing.T) {
	t.Parallel()
	if err := ValidateCommitSHA("0123456789abcdef0123456789abcdef01234567"); err != nil {
		t.Fatalf("ValidateCommitSHA(valid) = %v", err)
	}
	for _, sha := range []string{
		"", "0123456789ab", "0123456789abcdef0123456789abcdef0123456g",
		"0123456789ABCDEF0123456789ABCDEF01234567",
	} {
		if err := ValidateCommitSHA(sha); err == nil {
			t.Errorf("ValidateCommitSHA(%q) accepted", sha)
		}
	}
}

func TestAuthorizePublisherBindsOnePublisherToOneTransport(t *testing.T) {
	t.Parallel()
	first, second := &Transport{}, &Transport{}
	if err := first.AuthorizePublisher(nil); err == nil {
		t.Error("AuthorizePublisher(nil) claimed the authority")
	}
	p := &Publisher{}
	if err := first.AuthorizePublisher(p); err != nil {
		t.Fatal(err)
	}
	if err := second.AuthorizePublisher(p); !errors.Is(err, ErrTransportAuthorityClaimed) {
		t.Errorf("a second transport claimed a bound publisher: %v", err)
	}
	if second.publisher != nil || p.transport != first {
		t.Error("the refused claim rebound the publisher")
	}
}

func TestWithoutGitIndexFileDropsEveryIndexEntry(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=/bin", "GIT_INDEX_FILE=/scratch/index", "GIT_DIR=/repo/.git", "GIT_INDEX_FILE=/other/index"}
	want := []string{"PATH=/bin", "GIT_DIR=/repo/.git"}
	if got := withoutGitIndexFile(env); !slices.Equal(got, want) {
		t.Errorf("withoutGitIndexFile = %q, want %q", got, want)
	}
}

func TestPushHeadReobservesOnceAfterALostLease(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reobserveFails bool
		conflict       bool
	}{
		"foreign state conflicts":             {conflict: true},
		"failed re-observation is no verdict": {reobserveFails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := newLocalRemote(t)
			co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
			if err != nil {
				t.Fatal(err)
			}
			head := candidateHead(t, co)
			gated := testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))
			racer := remote.baseSHA
			reobserve := ":"
			if tc.reobserveFails {
				reobserve = "exit 128"
			}
			real, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(t.TempDir(), "calls")
			script := "#!/bin/sh\nlog='" + calls + "'\nfor a in \"$@\"; do case \"$a\" in\n" +
				"push) echo push >> \"$log\"; if [ ! -e \"$log.raced\" ]; then : > \"$log.raced\"; '" + real +
				"' --git-dir='" + remote.bare + "' update-ref 'refs/heads/" + gated.Branch() + "' " + racer + " || exit 99; fi; break;;\n" +
				"ls-remote) echo ls-remote >> \"$log\"; if [ -e \"$log.raced\" ]; then " + reobserve + "; fi; break;;\n" +
				"esac; done\nexec '" + real + "' \"$@\"\n"
			wrapper := filepath.Join(t.TempDir(), "git")
			execfixture.Write(t, wrapper, []byte(script), 0o700)
			remote.transport.gitPath = wrapper

			res, err := remote.transport.PushHead(t.Context(), co, gated)
			if tc.conflict {
				if !errors.Is(err, ErrPublicationConflict) {
					t.Errorf("PushHead = %+v, %v; want %v", res, err, ErrPublicationConflict)
				}
			} else if err == nil || errors.Is(err, ErrPublicationConflict) {
				t.Errorf("PushHead = %+v, %v; want a transport failure, not a conflict", res, err)
			}
			if got := gitOut(t, remote.bare, "rev-parse", "refs/heads/"+gated.Branch()); got != racer {
				t.Errorf("branch = %s, want the racer's %s", got, racer)
			}
			log, err := os.ReadFile(calls) //nolint:gosec // test-owned call log
			if err != nil {
				t.Fatal(err)
			}
			if want := "ls-remote\npush\nls-remote\n"; string(log) != want {
				t.Errorf("git calls = %q, want one push and one re-observation %q", log, want)
			}
		})
	}
}
