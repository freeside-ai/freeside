package publish

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/repotemplate"
)

func testIdentityInput(repo, headSHA string) IdentityInput {
	return IdentityInput{
		Repo:            repo,
		BaseRef:         "main",
		SourceHeadSHA:   headSHA,
		ArtifactDigests: []domain.Digest{domain.Digest("sha256:" + strings.Repeat("ab", 32))},
	}
}

func testBranch(t *testing.T, in IdentityInput) string {
	t.Helper()
	id, err := DeriveIdentity(in)
	if err != nil {
		t.Fatal(err)
	}
	return id.BranchName()
}

func testGatedHead(t *testing.T, tr *Transport, in IdentityInput) GatedHead {
	t.Helper()
	if tr.publisher == nil {
		if err := tr.AuthorizePublisher(&Publisher{}); err != nil {
			t.Fatal(err)
		}
	}
	gated, err := gateHead(in, testBranch(t, in), tr.publisher)
	if err != nil {
		t.Fatal(err)
	}
	return gated
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{
		"-c", "user.name=fixture",
		"-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgsign=false",
		"-c", "protocol.file.allow=always",
		"-c", "maintenance.auto=false",
		"-c", "gc.auto=0",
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

type localRemote struct {
	transport *Transport
	repo      string
	bare      string
	baseSHA   string
	work      string
}

func newLocalRemote(t *testing.T) *localRemote {
	t.Helper()
	return newLocalRemoteForRepo(t, "owner/example")
}

var localRemoteTemplates repotemplate.Cache[string]

func newLocalRemoteForRepo(t *testing.T, repo string) *localRemote {
	t.Helper()
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		t.Fatalf("fixture repo %q is not owner/name", repo)
	}
	bareRel := filepath.Join("remote", owner, name+".git")
	dir, baseSHA := localRemoteTemplates.Copy(t, repo, func() (string, string) {
		dir := t.TempDir()
		bare := filepath.Join(dir, bareRel)
		if err := os.MkdirAll(filepath.Dir(bare), 0o750); err != nil {
			t.Fatal(err)
		}
		gitOut(t, "", "init", "--bare", "--initial-branch=main", bare)
		work := filepath.Join(dir, "work")
		gitOut(t, "", "init", "--initial-branch=main", work)
		if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("one\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitOut(t, work, "add", "a.txt")
		gitOut(t, work, "commit", "-m", "one")
		gitOut(t, work, "push", bare, "main:main")
		return dir, gitOut(t, work, "rev-parse", "HEAD")
	})
	root := filepath.Join(dir, "remote")
	return &localRemote{
		transport: &Transport{
			tokens:        staticTokenSource{tok: stubToken()},
			gitPath:       "git",
			remoteBase:    "file://" + root,
			scheme:        "file",
			credentialDir: t.TempDir(),
		},
		repo:    repo,
		bare:    filepath.Join(dir, bareRel),
		baseSHA: baseSHA,
		work:    filepath.Join(dir, "work"),
	}
}

func (r *localRemote) emptyObjectStore(t *testing.T) {
	t.Helper()
	objects := filepath.Join(r.bare, "objects")
	if err := os.RemoveAll(objects); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(objects, 0o700); err != nil {
		t.Fatal(err)
	}
}

func checkoutDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "checkout")
}

func candidateHead(t *testing.T, co Checkout) string {
	t.Helper()
	tree := gitOut(t, co.Dir(), "rev-parse", co.BaseSHA()+"^{tree}")
	return gitOut(t, co.Dir(), "commit-tree", tree, "-p", co.BaseSHA(), "-m", "candidate")
}

func TestFetchBaseMaterializesExactBase(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	dir := checkoutDir(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, dir)
	if err != nil {
		t.Fatalf("FetchBase: %v", err)
	}
	if co.Dir() != dir || co.BaseSHA() != remote.baseSHA || co.Repo() != remote.repo || co.BaseRef() != "main" {
		t.Errorf("checkout = %+v", co)
	}
	if head := gitOut(t, dir, "rev-parse", "HEAD"); head != remote.baseSHA {
		t.Errorf("HEAD = %s, want %s", head, remote.baseSHA)
	}
	if anchor := gitOut(t, dir, "rev-parse", transportAnchorRef); anchor != remote.baseSHA {
		t.Errorf("anchor = %s, want %s", anchor, remote.baseSHA)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); !os.IsNotExist(err) {
		t.Error("fetch materialized working-tree content; the checkout must stay plumbing-only")
	}
}

func TestFetchBaseRefusesSHAAbsentFromRemote(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	missing := strings.Repeat("deadbeef", 5)
	_, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", missing, checkoutDir(t))
	if !errors.Is(err, ErrRemoteMissingBase) {
		t.Errorf("error = %v, want ErrRemoteMissingBase", err)
	}
}

func TestFetchBaseRefusesSHAOffTheBaseBranch(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	gitOut(t, remote.work, "checkout", "-b", "side")
	if err := os.WriteFile(filepath.Join(remote.work, "side.txt"), []byte("side\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, remote.work, "add", "side.txt")
	gitOut(t, remote.work, "commit", "-m", "side")
	sideSHA := gitOut(t, remote.work, "rev-parse", "HEAD")
	gitOut(t, remote.work, "push", remote.bare, "side:side")
	_, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", sideSHA, checkoutDir(t))
	if !errors.Is(err, ErrRemoteMissingBase) {
		t.Errorf("error = %v, want ErrRemoteMissingBase", err)
	}
}

func TestFetchBaseRefusesMissingBranch(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	_, err := remote.transport.FetchBase(t.Context(), remote.repo, "absent", remote.baseSHA, checkoutDir(t))
	if !errors.Is(err, ErrRemoteMissingBase) {
		t.Errorf("error = %v, want ErrRemoteMissingBase", err)
	}
}

func TestValidBranchNameAgreesWithGit(t *testing.T) {
	t.Parallel()
	corpus := []string{
		"main", "release-1.2", "a_b", "x.y/z", "freeside/publish/0123abcd",
		"a/b/c/d", "A/B", "0", "a-", "-a", "a.b.c", "a..b", "a...b",
		".hidden", "a/.hidden", "a/b/.hidden", "hidden.", "a/hidden.",
		"a.lock", "a/b.lock", "a.lock/b", "a/b/c.lock", "lock", "a.locked",
		"", "/", "//", "a//b", "a/", "/a", "a/b/", "././.",
		"a b", "a\tb", "a\nb", "a\x7fb", "a\x01b",
		"a:b", "a?b", "a*b", "a[b", "a\\b", "a~b", "a^b", "a@{1}", "@{",
		"@", "a@b", "HEAD", "refs/heads/x", "..", "...",
		strings.Repeat("a", 255), strings.Repeat("a", 256),
	}
	for _, name := range corpus {
		if !validBranchName(name) {
			continue
		}
		cmd := exec.Command("git", "check-ref-format", "refs/heads/"+name) //nolint:gosec // G204: test-authored corpus
		cmd.Env = gitenv.Scrubbed()
		if err := cmd.Run(); err != nil {
			t.Errorf("validBranchName(%q) accepted a name git rejects (%v)", name, err)
		}
	}
	for _, name := range []string{"-flag", strings.Repeat("a", 256), "a/.hidden", "a/b.lock"} {
		if validBranchName(name) {
			t.Errorf("validBranchName(%q) = true; the gate must stay stricter here", name)
		}
	}
}

func TestFetchBaseAcceptsRelativeDir(t *testing.T) {
	remote := newLocalRemote(t)
	t.Chdir(t.TempDir())
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, "nested/checkout")
	if err != nil {
		t.Fatalf("FetchBase with a relative dir: %v", err)
	}
	if !filepath.IsAbs(co.Dir()) {
		t.Errorf("checkout dir %q is not absolute", co.Dir())
	}
	if head := gitOut(t, co.Dir(), "rev-parse", "HEAD"); head != remote.baseSHA {
		t.Errorf("HEAD = %s, want %s", head, remote.baseSHA)
	}
	head := candidateHead(t, co)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))); err != nil {
		t.Errorf("PushHead over a relatively-named checkout: %v", err)
	}
}

func TestFetchBaseDoesNotInferMissingBaseFromFailure(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	remote.emptyObjectStore(t)

	_, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err == nil {
		t.Fatal("fetch from a remote with no objects succeeded")
	}
	if errors.Is(err, ErrRemoteMissingBase) {
		t.Errorf("a transport failure was reported as definitive base drift: %v", err)
	}
}

func TestFetchBaseRefusesClaimedDir(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	dir := checkoutDir(t)
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, dir); err == nil {
		t.Error("FetchBase reused a directory another call already claimed")
	}
}

type countingTokenSource struct {
	mints int
}

func (c *countingTokenSource) Token(context.Context, string) (InstallationToken, error) {
	c.mints++
	return stubToken(), nil
}

func TestRejectedCallsMintNoToken(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	counter := &countingTokenSource{}
	tr := &Transport{tokens: counter, gitPath: "git", remoteBase: remote.transport.remoteBase, scheme: "file", credentialDir: t.TempDir()}

	if _, err := tr.FetchBase(t.Context(), remote.repo, "absent branch name", remote.baseSHA, checkoutDir(t)); err == nil {
		t.Fatal("invalid base ref accepted")
	}
	if _, err := tr.PushHead(t.Context(), Checkout{dir: t.TempDir(), baseSHA: remote.baseSHA}, testGatedHead(t, tr, testIdentityInput(remote.repo, remote.baseSHA))); err == nil {
		t.Fatal("unbound checkout accepted")
	}
	if counter.mints != 0 {
		t.Errorf("rejected calls minted %d tokens, want 0", counter.mints)
	}

	co, err := tr.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if counter.mints != 1 {
		t.Errorf("successful fetch minted %d tokens, want 1", counter.mints)
	}
	head := candidateHead(t, co)
	if _, err := tr.PushHead(t.Context(), co, testGatedHead(t, tr, testIdentityInput(remote.repo, head))); err != nil {
		t.Fatal(err)
	}
	if counter.mints < 2 {
		t.Errorf("successful push minted no token (total %d)", counter.mints)
	}
}

func TestPushHeadUsesDeclaredCapabilityBranch(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	gated := testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))
	gated.branch = "feat/meaningful-task"
	for i := 0; i < 2; i++ {
		result, err := remote.transport.PushHead(t.Context(), co, gated)
		if err != nil || result.Created != (i == 0) {
			t.Fatalf("push %d = %+v, %v", i, result, err)
		}
	}
	if got := gitOut(t, remote.bare, "rev-parse", "refs/heads/"+gated.Branch()); got != head {
		t.Fatalf("declared branch head = %s", got)
	}
	if refs := gitOut(t, remote.bare, "for-each-ref", "--format=%(refname)", "refs/heads/freeside/"); refs != "" {
		t.Fatalf("push also created default branch: %s", refs)
	}
}

func TestPushHeadConvergesOnIdenticalHead(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	in := testIdentityInput(remote.repo, head)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, in)); err != nil {
		t.Fatal(err)
	}
	refsBefore := gitOut(t, remote.bare, "for-each-ref")
	res, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, in))
	if err != nil {
		t.Fatalf("re-push: %v", err)
	}
	if res.Created {
		t.Error("re-push of the identical head reported Created=true")
	}
	if refsAfter := gitOut(t, remote.bare, "for-each-ref"); refsAfter != refsBefore {
		t.Errorf("re-push changed remote refs:\nbefore: %s\nafter: %s", refsBefore, refsAfter)
	}
}

func TestPushHeadRefusesForeignBranch(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	in := testIdentityInput(remote.repo, head)
	branch := testBranch(t, in)
	gitOut(t, remote.work, "push", remote.bare, remote.baseSHA+":refs/heads/"+branch)
	_, err = remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, in))
	if !errors.Is(err, ErrPublicationConflict) {
		t.Errorf("error = %v, want ErrPublicationConflict", err)
	}
	if got := gitOut(t, remote.bare, "rev-parse", "refs/heads/"+branch); got != remote.baseSHA {
		t.Errorf("foreign branch moved to %s; create-only push must never move a ref", got)
	}
}

func TestPushHeadMovesOnlyTheIntendedRef(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	gitOut(t, co.Dir(), "branch", "extra", head)
	gitOut(t, co.Dir(), "tag", "v9", head)
	in := testIdentityInput(remote.repo, head)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, in)); err != nil {
		t.Fatal(err)
	}
	refs := gitOut(t, remote.bare, "for-each-ref", "--format=%(refname)")
	want := "refs/heads/" + testBranch(t, in) + "\nrefs/heads/main"
	if refs != want {
		t.Errorf("remote refs after push:\n%s\nwant exactly:\n%s", refs, want)
	}
}

func TestPushHeadRefusesHeadMissingFromCheckout(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("deadbeef", 5)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, missing))); err == nil {
		t.Error("PushHead accepted a head absent from the checkout")
	}
}

func TestPushHeadRefusesUngatedHead(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	counter := &countingTokenSource{}
	tr := &Transport{tokens: counter, gitPath: "git", remoteBase: remote.transport.remoteBase, scheme: "file", credentialDir: t.TempDir()}
	co, err := tr.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	mintsAfterFetch := counter.mints

	if _, err := tr.PushHead(t.Context(), co, GatedHead{}); !errors.Is(err, ErrUngatedPublication) {
		t.Errorf("error = %v, want ErrUngatedPublication", err)
	}
	if counter.mints != mintsAfterFetch {
		t.Errorf("ungated push minted %d tokens, want 0", counter.mints-mintsAfterFetch)
	}
	branch := testBranch(t, testIdentityInput(remote.repo, head))
	if refs := gitOut(t, remote.bare, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, branch) {
		t.Errorf("ungated push created %s; remote refs: %s", branch, refs)
	}

	other := testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))
	if _, err := tr.PushHead(t.Context(), co, other); !errors.Is(err, ErrUngatedPublication) {
		t.Errorf("error = %v, want ErrUngatedPublication for a foreign publisher's gate", err)
	}
	if counter.mints != mintsAfterFetch {
		t.Errorf("foreign-gated push minted %d tokens, want 0", counter.mints-mintsAfterFetch)
	}
	if refs := gitOut(t, remote.bare, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, branch) {
		t.Errorf("foreign-gated push created %s; remote refs: %s", branch, refs)
	}
}

func TestGatedHeadIsSealed(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(GatedHead{})
	for i := range typ.NumField() {
		if f := typ.Field(i); f.IsExported() {
			t.Errorf("GatedHead.%s is exported; the capability must be unforgeable and immutable outside the package", f.Name)
		}
	}
	for _, name := range []string{"Repo", "BaseRef", "SourceHeadSHA"} {
		m, ok := typ.MethodByName(name)
		if !ok {
			t.Errorf("GatedHead has no %s accessor", name)
			continue
		}
		if m.Type.NumOut() != 1 || m.Type.Out(0).Kind() != reflect.String {
			t.Errorf("GatedHead.%s does not read a single string", name)
		}
	}
	m, ok := typ.MethodByName("Identity")
	if !ok || m.Type.NumOut() != 1 || m.Type.Out(0) != reflect.TypeOf(Identity{}) {
		t.Errorf("GatedHead.Identity does not read a single Identity")
	}
}

func TestNoExportedGatedHeadMint(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			if fn.Recv != nil && !exportedReceiver(fn.Recv) {
				continue
			}
			for _, res := range fn.Type.Results.List {
				if mentionsGatedHead(res.Type) {
					t.Errorf(
						"%s: exported %s returns a GatedHead; the capability must be mintable only on the gated publication path",
						fset.Position(fn.Pos()), fn.Name.Name,
					)
				}
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no production sources")
	}
}

func exportedReceiver(recv *ast.FieldList) bool {
	if len(recv.List) == 0 {
		return false
	}
	found := false
	ast.Inspect(recv.List[0].Type, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			found = id.IsExported()
		}
		return !found
	})
	return found
}

func mentionsGatedHead(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "GatedHead" {
			found = true
		}
		return !found
	})
	return found
}

func TestPushHeadRefusesUnboundCheckout(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	stray := t.TempDir()
	gitOut(t, "", "init", "--initial-branch=main", stray)
	if err := os.WriteFile(filepath.Join(stray, "x.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, stray, "add", "x.txt")
	gitOut(t, stray, "commit", "-m", "stray")
	strayHead := gitOut(t, stray, "rev-parse", "HEAD")
	if _, err := remote.transport.PushHead(t.Context(), Checkout{dir: stray, baseSHA: strayHead}, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, strayHead))); err == nil {
		t.Error("PushHead accepted a checkout the transport never minted")
	}
	forged := Checkout{dir: stray, baseSHA: strayHead, baseRef: "main", repo: remote.repo, owner: remote.transport}
	if _, err := remote.transport.PushHead(t.Context(), forged, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, strayHead))); err == nil {
		t.Error("PushHead accepted a repository without the transport's repo binding")
	}
}

func TestFetchBaseStampsRepositoryIDBinding(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if co.RepositoryID() != stubRepositoryID {
		t.Errorf("checkout repository id = %d, want %d", co.RepositoryID(), stubRepositoryID)
	}
	stamp, err := os.ReadFile(filepath.Join(co.Dir(), ".git", "freeside-repository-id"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "8675309\n"; string(stamp) != want {
		t.Errorf("stamp = %q, want %q", stamp, want)
	}
}

func TestFetchBaseRefusesTokenWithoutRepositoryID(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	remote.transport.tokens = staticTokenSource{tok: InstallationToken{Token: Secret(stubTokenValue)}}
	dir := checkoutDir(t)
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, dir); err == nil {
		t.Fatal("FetchBase materialized a checkout with no canonical repository id")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("failed FetchBase left the claimed directory behind: %v", err)
	}
}

func TestReadRepoIDBindingRefusesMalformedStamps(t *testing.T) {
	t.Parallel()
	const canary = "credential-canary"
	for name, stamp := range map[string]string{
		"empty":          "",
		"not a decimal":  canary + "\n",
		"nul byte":       "\x00" + canary + "\n",
		"zero":           "0\n",
		"negative":       "-8675309\n",
		"plus sign":      "+8675309\n",
		"leading zero":   "08675309\n",
		"trailing space": "8675309 \n",
		"double newline": "8675309\n\n",
		"trailing junk":  "8675309" + canary + "\n",
		"oversized":      strings.Repeat("8675309", 12) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := writeRepoIDStamp(t, stamp)
			_, err := readRepoIDBinding(dir)
			if !errors.Is(err, ErrGitTransport) {
				t.Fatalf("readRepoIDBinding(%q) = %v, want %v", stamp, err, ErrGitTransport)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("refusal echoes the rejected binding content: %v", err)
			}
		})
	}
	for _, stamp := range []string{"8675309\n", "8675309"} {
		if id, err := readRepoIDBinding(writeRepoIDStamp(t, stamp)); err != nil || id != 8675309 {
			t.Errorf("readRepoIDBinding(%q) = %d, %v, want 8675309", stamp, id, err)
		}
	}
}

func writeRepoIDStamp(t *testing.T, stamp string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, filepath.FromSlash(transportRepoIDPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(stamp), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPushHeadRefusesBrokenRepositoryIDBinding(t *testing.T) {
	t.Parallel()
	const canary = "credential-canary"
	cases := []struct {
		name   string
		remove bool
		stamp  string
	}{
		{name: "absent", remove: true},
		{name: "not a decimal", stamp: canary + "\n"},
		{name: "different repository", stamp: "424242\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := newLocalRemote(t)
			co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
			if err != nil {
				t.Fatal(err)
			}
			head := candidateHead(t, co)
			path := filepath.Join(co.Dir(), ".git", "freeside-repository-id")
			if tc.remove {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(tc.stamp), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head)))
			if !errors.Is(err, ErrGitTransport) {
				t.Fatalf("PushHead on a broken repository id binding: %v", err)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("refusal echoes the rejected binding content: %v", err)
			}
		})
	}
}

func TestPushHeadRefusesRebindTrustedRepositoryID(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	rebound := stubToken()
	rebound.RepositoryID = stubRepositoryID + 1
	remote.transport.tokens = staticTokenSource{tok: rebound}
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))); !errors.Is(err, ErrGitTransport) {
		t.Errorf("PushHead under a rebound trusted repository id: %v", err)
	}
}

func TestPushHeadRefusedStampMintsNoToken(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	if err := os.Remove(filepath.Join(co.Dir(), ".git", "freeside-repository-id")); err != nil {
		t.Fatal(err)
	}
	counter := &countingTokenSource{}
	remote.transport.tokens = counter
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))); err == nil {
		t.Fatal("unstamped checkout accepted")
	}
	if counter.mints != 0 {
		t.Errorf("refused stamp minted %d tokens, want 0", counter.mints)
	}
}

func TestPushHeadRefusesCheckoutBoundToOtherRepo(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput("owner/other", head))); err == nil {
		t.Error("PushHead pushed to a repository the checkout is not bound to")
	}
}

func TestPushHeadRefusesIdentityOffTheFetchedBaseRef(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	in := testIdentityInput(remote.repo, head)
	in.BaseRef = "release"
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, in)); err == nil {
		t.Error("PushHead accepted an identity whose base ref is not the fetched one")
	}
}

func TestCheckoutIsSealed(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(Checkout{})
	for i := range typ.NumField() {
		if f := typ.Field(i); f.IsExported() {
			t.Errorf("Checkout.%s is exported; the capability must be unforgeable and immutable outside the package", f.Name)
		}
	}
	for _, name := range []string{"Dir", "BaseSHA", "BaseRef", "Repo"} {
		m, ok := typ.MethodByName(name)
		if !ok {
			t.Errorf("Checkout has no %s accessor", name)
			continue
		}
		if m.Type.NumOut() != 1 || m.Type.Out(0).Kind() != reflect.String {
			t.Errorf("Checkout.%s does not read a single string", name)
		}
	}
	if m, ok := typ.MethodByName("RepositoryID"); !ok {
		t.Error("Checkout has no RepositoryID accessor")
	} else if m.Type.NumOut() != 1 || m.Type.Out(0).Kind() != reflect.Int64 {
		t.Error("Checkout.RepositoryID does not read a single int64")
	}
}

func TestPushHeadRefusesBaseMismatch(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	forged := Checkout{dir: co.Dir(), baseSHA: head, baseRef: "main", repo: remote.repo, repositoryID: stubRepositoryID, owner: remote.transport}
	if _, err := remote.transport.PushHead(t.Context(), forged, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))); err == nil {
		t.Error("PushHead accepted a checkout whose claimed base is not the enforced base")
	}
}

func TestPushHeadRefusesHeadOffTheBase(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	tree := gitOut(t, co.Dir(), "rev-parse", co.BaseSHA()+"^{tree}")
	orphan := gitOut(t, co.Dir(), "commit-tree", tree, "-m", "orphan")
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, orphan))); err == nil {
		t.Error("PushHead accepted a head that does not descend from the enforced base")
	}
}
