package publish_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func liveGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{
		"-c", "user.name=freeside-live-test",
		"-c", "user.email=live-test@freeside.invalid",
		"-c", "commit.gpgsign=false",
	}
	cmd := exec.Command("git", append(base, args...)...) //nolint:gosec // G204: test-authored fixture arguments
	cmd.Env = gitenv.Scrubbed()
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestLiveTransportFetchPush(t *testing.T) {
	t.Parallel()
	m, repo, _ := newLiveMinter(t)
	baseRef := os.Getenv("FREESIDE_PUBLISH_LIVE_BASE")
	if baseRef == "" {
		baseRef = "main"
	}
	ctx := context.Background()
	ts := publish.NewCachedTokenSource(m, time.Now)
	tr, err := publish.NewTransport(ts, publish.TransportOptions{CredentialDir: filepath.Join(t.TempDir(), "git-credentials")})
	if err != nil {
		t.Fatal(err)
	}

	remoteHead := liveGit(t, "", "ls-remote", "https://github.com/"+repo+".git", "refs/heads/"+baseRef)
	baseSHA, _, ok := strings.Cut(remoteHead, "\t")
	if !ok || len(baseSHA) != 40 {
		t.Fatalf("could not resolve live base tip from %q", remoteHead)
	}

	co, err := tr.FetchBase(ctx, repo, baseRef, baseSHA, filepath.Join(t.TempDir(), "checkout"))
	if err != nil {
		t.Fatalf("live FetchBase: %v", err)
	}
	if co.RepositoryID() <= 0 {
		t.Fatalf("live checkout repository id = %d", co.RepositoryID())
	}
	stamp, err := os.ReadFile(filepath.Join(co.Dir(), ".git", "freeside-repository-id")) //nolint:gosec // G703: checkout under this test's TempDir
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d\n", co.RepositoryID()); string(stamp) != want {
		t.Errorf("live repository id stamp = %q, want %q", stamp, want)
	}

	nonce := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	tree := liveGit(t, co.Dir(), "rev-parse", co.BaseSHA()+"^{tree}")
	head := liveGit(t, co.Dir(), "commit-tree", tree, "-p", co.BaseSHA(), "-m", "freeside live transport check "+nonce+" (no content change)")
	in := publish.IdentityInput{
		Repo:            repo,
		BaseRef:         baseRef,
		SourceHeadSHA:   head,
		ArtifactDigests: []domain.Digest{domain.Digest("sha256:" + strings.Repeat("ab", 32))},
	}
	id, err := publish.DeriveIdentity(in)
	if err != nil {
		t.Fatal(err)
	}
	branch := id.BranchName()
	gated := publish.GateHeadForTest(t, tr, in)

	client := &http.Client{Timeout: 30 * time.Second}

	res, err := tr.PushHead(ctx, co, gated)
	if err != nil {
		t.Fatalf("live PushHead: %v", err)
	}
	if !res.Created {
		t.Fatal("first live push reported Created=false; this run did not create the branch")
	}
	defer cleanupLiveBranch(t, client, "https://api.github.com", ts, repo, branch, head)
	again, err := tr.PushHead(ctx, co, gated)
	if err != nil {
		t.Fatalf("live re-push: %v", err)
	}
	if again.Created {
		t.Error("live re-push of the identical head reported Created=true")
	}
	confirm := liveGit(t, "", "ls-remote", "https://github.com/"+repo+".git", "refs/heads/"+branch)
	if got, _, _ := strings.Cut(confirm, "\t"); got != head {
		t.Errorf("live branch = %q, want %s", got, head)
	}
}

func cleanupLiveBranch(t *testing.T, client *http.Client, baseURL string, ts publish.TokenSource, repo, branch, wantHead string) {
	t.Helper()
	tok, err := ts.Token(context.Background(), repo)
	if err != nil {
		t.Logf("cleanup: token: %v", err)
		return
	}
	auth := "Bearer " + tok.Token.Reveal()
	body, err := doLiveCleanupRequest(context.Background(), client, http.MethodGet,
		fmt.Sprintf("%s/repos/%s/git/ref/heads/%s", baseURL, repo, url.PathEscape(branch)),
		nil, auth, http.StatusOK, http.StatusNotFound)
	if err != nil {
		t.Logf("cleanup: read branch %s: %v", branch, err)
		return
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &ref); err != nil {
		t.Logf("cleanup: decode branch %s: %v", branch, err)
		return
	}
	if ref.Object.SHA != wantHead {
		t.Logf("cleanup: branch %s is at %s, not this run's head; leaving it alone", branch, ref.Object.SHA)
		return
	}
	if _, err := doLiveCleanupRequest(context.Background(), client, http.MethodDelete,
		fmt.Sprintf("%s/repos/%s/git/refs/heads/%s", baseURL, repo, url.PathEscape(branch)),
		nil, auth, http.StatusNoContent, http.StatusNotFound); err != nil {
		t.Logf("cleanup: delete branch %s: %v", branch, err)
	}
}

func TestCleanupLiveBranchEscapesNameAndPreservesForeignHead(t *testing.T) {
	t.Parallel()
	const branch = "feat/a#b&c+d%2Fe"
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprint(foreign), func(t *testing.T) {
			deleted := false
			client := &http.Client{Transport: cleanupTransportFunc(func(req *http.Request) (*http.Response, error) {
				status := http.StatusOK
				body := `{"object":{"sha":"ours"}}`
				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/repos/freeside-ai/evidence-repo/git/ref/heads/"+branch:
					if foreign {
						body = `{"object":{"sha":"foreign"}}`
					}
				case req.Method == http.MethodDelete && req.URL.Path == "/repos/freeside-ai/evidence-repo/git/refs/heads/"+branch:
					deleted = true
					status = http.StatusNoContent
					body = ""
				default:
					t.Fatalf("unexpected cleanup request: %s %s", req.Method, req.URL.RequestURI())
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			cleanupLiveBranch(t, client, "https://api.github.test", testTokenSource(), "freeside-ai/evidence-repo", branch, "ours")
			if deleted == foreign {
				t.Fatalf("deleted = %t, foreign head = %t", deleted, foreign)
			}
		})
	}
}
