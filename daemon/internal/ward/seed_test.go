package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const testBaseSHA = "0123456789abcdef0123456789abcdef01234567"

func testBaseRevision() domain.BaseRevision {
	return domain.BaseRevision{
		Repo:         "example/repo",
		RepositoryID: 42,
		BaseRef:      "main",
		BaseSHA:      testBaseSHA,
	}
}

func writeSeedCheckout(t *testing.T, root, sha string) string {
	t.Helper()
	return writeSeedCheckoutFor(t, root, sha, testBaseRevision().Repo, testBaseRevision().RepositoryID)
}

func writeSeedCheckoutFor(t *testing.T, root, sha, repo string, repositoryID int64) string {
	t.Helper()
	dir := filepath.Join(root, "checkout")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := seedBindingConfig(repo)
	if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, filepath.FromSlash(seedRepoBindingIDPath)),
		[]byte(strconv.FormatInt(repositoryID, 10)+"\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte(sha+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func seedBindingConfig(repo string) string {
	return "[core]\n" +
		"\trepositoryformatversion = 0\n" +
		"\tfilemode = true\n" +
		"\tbare = false\n" +
		"\tlogallrefupdates = true\n" +
		"\tignorecase = true\n" +
		"\tprecomposeunicode = true\n" +
		"[freeside \"transport\"]\n\trepo = " + repo + "\n"
}

func writeGitConfig(t *testing.T, dir, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceSeedValidate(t *testing.T) {
	t.Parallel()
	valid := WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: testBaseRevision()}
	if err := valid.validate(); err != nil {
		t.Fatalf("valid base_checkout seed: validate() = %v, want nil", err)
	}
	if err := (WorkspaceSeed{Mode: SeedBlank}).validate(); err != nil {
		t.Fatalf("valid blank seed: validate() = %v, want nil", err)
	}

	cases := []struct {
		name string
		seed WorkspaceSeed
	}{
		{"zero value", WorkspaceSeed{}},
		{"unknown mode", WorkspaceSeed{Mode: SeedMode("base-checkout")}},
		{"blank with source", WorkspaceSeed{Mode: SeedBlank, SourceDir: "/seeds/checkout"}},
		{"blank with base", WorkspaceSeed{Mode: SeedBlank, Base: testBaseRevision()}},
		{"missing source", WorkspaceSeed{Mode: SeedBaseCheckout, Base: testBaseRevision()}},
		{"relative source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "seeds/checkout", Base: testBaseRevision()}},
		{"root source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/", Base: testBaseRevision()}},
		{"uncleaned source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/../seeds/checkout", Base: testBaseRevision()}},
		{"traversal source", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/../../etc", Base: testBaseRevision()}},
		{"source with container delimiter", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/other:/etc", Base: testBaseRevision()}},
		{"source with control character", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/check\nout", Base: testBaseRevision()}},
		{"missing base", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout"}},
		{"base without repo", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{RepositoryID: 42, BaseRef: "main", BaseSHA: testBaseSHA}}},
		{"base without repository id", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", BaseRef: "main", BaseSHA: testBaseSHA}}},
		{"base without ref", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseSHA: testBaseSHA}}},
		{"abbreviated base sha", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseRef: "main", BaseSHA: testBaseSHA[:12]}}},
		{"uppercase base sha", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseRef: "main", BaseSHA: strings.ToUpper(testBaseSHA)}}},
		{"ref-shaped base sha", WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/seeds/checkout", Base: domain.BaseRevision{Repo: "example/repo", RepositoryID: 42, BaseRef: "main", BaseSHA: "refs/heads/main"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.seed.validate(); !errors.Is(err, ErrInvalidHandoffSpec) {
				t.Errorf("validate() = %v, want ErrInvalidHandoffSpec", err)
			}
		})
	}
}

func TestAllSeedModesValid(t *testing.T) {
	t.Parallel()
	if SeedMode("").valid() {
		t.Error("the zero SeedMode is valid; it must not be")
	}
	for _, m := range AllSeedModes {
		if !m.valid() {
			t.Errorf("AllSeedModes carries %q, which valid() rejects", m)
		}
	}
	seen := map[SeedMode]bool{}
	for _, m := range AllSeedModes {
		if seen[m] {
			t.Errorf("AllSeedModes repeats %q", m)
		}
		seen[m] = true
	}
}

const dropField = "\x00drop"

func TestVerifyBaseProof(t *testing.T) {
	t.Parallel()
	const nonce = "0123456789abcdef0123456789abcdef"
	const tree = "feedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedface"
	good := []byte("nonce=" + nonce + "\ngit_dir=present\nhead_detached=yes\nbase_sha=" + testBaseSHA +
		"\nworktree=clean\ngit_replacements=absent\nirregular=absent\ntree_sha256=" + tree + "\n")

	got, err := verifyBaseProof(good, nonce, tree, nil)
	if err != nil {
		t.Fatalf("conforming proof: %v, want nil", err)
	}
	if got != testBaseSHA {
		t.Errorf("observed base = %q, want %q", got, testBaseSHA)
	}
	for _, colliding := range []string{baseProofNonceKey, baseProofTreeKey, baseProofSHAKey} {
		if _, err := verifyBaseProof(good, nonce, tree, map[string]string{colliding: "x"}); err == nil {
			t.Errorf("colliding extra expectation %q accepted", colliding)
		}
	}

	proofWith := func(overrides map[string]string) string {
		fields := []struct{ key, val string }{
			{baseProofNonceKey, nonce},
			{baseProofGitDirKey, "present"},
			{baseProofDetachedKey, "yes"},
			{baseProofSHAKey, testBaseSHA},
			{baseProofWorktreeKey, "clean"},
			{baseProofReplacementsKey, "absent"},
			{baseProofIrregularKey, "absent"},
			{baseProofTreeKey, tree},
		}
		var b strings.Builder
		for _, f := range fields {
			v, replaced := overrides[f.key]
			if replaced && v == dropField {
				continue
			}
			if !replaced {
				v = f.val
			}
			b.WriteString(f.key + "=" + v + "\n")
		}
		return b.String()
	}

	cases := []struct {
		name  string
		proof string
	}{
		{"empty", ""},
		{"omits nonce", proofWith(map[string]string{baseProofNonceKey: dropField})},
		{"omits git dir", proofWith(map[string]string{baseProofGitDirKey: dropField})},
		{"omits detached", proofWith(map[string]string{baseProofDetachedKey: dropField})},
		{"omits sha", proofWith(map[string]string{baseProofSHAKey: dropField})},
		{"omits worktree", proofWith(map[string]string{baseProofWorktreeKey: dropField})},
		{"omits replacements", proofWith(map[string]string{baseProofReplacementsKey: dropField})},
		{"omits irregular", proofWith(map[string]string{baseProofIrregularKey: dropField})},
		{"irregular entry present", proofWith(map[string]string{baseProofIrregularKey: "present"})},
		{"omits tree digest", proofWith(map[string]string{baseProofTreeKey: dropField})},
		{"foreign nonce", proofWith(map[string]string{baseProofNonceKey: strings.Repeat("f", 32)})},
		{"empty nonce", proofWith(map[string]string{baseProofNonceKey: ""})},
		{"no git dir", proofWith(map[string]string{baseProofGitDirKey: "absent"})},
		{"symbolic head", proofWith(map[string]string{baseProofDetachedKey: "no"})},
		{"dirty working tree", proofWith(map[string]string{baseProofWorktreeKey: "dirty"})},
		{"git comparison failed", proofWith(map[string]string{baseProofWorktreeKey: "error"})},
		{"replacement object present", proofWith(map[string]string{baseProofReplacementsKey: "present"})},
		{"replacement scan failed", proofWith(map[string]string{baseProofReplacementsKey: "error"})},
		{"tree digest mismatch", proofWith(map[string]string{baseProofTreeKey: strings.Repeat("a", 64)})},
		{"tree digest unset", proofWith(map[string]string{baseProofTreeKey: "none"})},
		{"unresolved sha", proofWith(map[string]string{baseProofSHAKey: "none"})},
		{"abbreviated sha", proofWith(map[string]string{baseProofSHAKey: testBaseSHA[:12]})},
		{"uppercase sha", proofWith(map[string]string{baseProofSHAKey: strings.ToUpper(testBaseSHA)})},
		{"ref-shaped sha", proofWith(map[string]string{baseProofSHAKey: "ref: refs/heads/main"})},
		{"unknown key", string(good) + "workspace_write=succeeded\n"},
		{"repeated key", string(good) + "base_sha=" + strings.Repeat("c", 40) + "\n"},
		{"repeated fixed key", string(good) + "git_dir=present\n"},
		{"not key=value", string(good) + "garbage\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sha, err := verifyBaseProof([]byte(tc.proof), nonce, tree, nil)
			wantCheckFailure(t, err, CheckObservedBaseIdentity)
			if sha != "" {
				t.Errorf("rejected proof still yielded a base %q", sha)
			}
		})
	}
}

func TestVerifyBaseProofNeverEchoesContent(t *testing.T) {
	t.Parallel()
	const nonce = "0123456789abcdef0123456789abcdef"
	const planted = "attacker-controlled-fixture-value"
	_, err := verifyBaseProof([]byte("nonce="+nonce+"\ngit_dir="+planted+"\nhead_detached=yes\nbase_sha="+testBaseSHA+
		"\nworktree=clean\ngit_replacements=absent\nirregular=absent\ntree_sha256="+strings.Repeat("e", 64)+"\n"), nonce, strings.Repeat("e", 64), nil)
	if err == nil {
		t.Fatal("unexpected value accepted, want a failure")
	}
	if strings.Contains(err.Error(), planted) {
		t.Errorf("failure echoes proof content: %v", err)
	}
	if strings.Contains(err.Error(), nonce) {
		t.Errorf("failure echoes the invocation nonce: %v", err)
	}
}

func TestCopySeedFileRefusesSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("host data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "entry")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	srcRoot, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close() //nolint:errcheck // read-only handle
	destDir := t.TempDir()
	destRoot, err := os.OpenRoot(destDir)
	if err != nil {
		t.Fatal(err)
	}
	defer destRoot.Close() //nolint:errcheck // test-owned destination handle
	_, _, _, err = copySeedFile(srcRoot, destRoot, "entry", 1<<20)
	wantCheckFailure(t, err, CheckWorkspaceSeeding)
	if _, statErr := os.Stat(filepath.Join(destDir, "entry")); statErr == nil {
		t.Error("a refused entry still produced a snapshot file")
	}
}

func TestCopySeedFileTakesModeFromTheDescriptor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "run.sh")
	//nolint:gosec // the executable bit is the property under test
	if err := os.WriteFile(src, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	srcRoot, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close() //nolint:errcheck // read-only handle
	destRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer destRoot.Close() //nolint:errcheck // test-owned destination handle
	_, _, perm, err := copySeedFile(srcRoot, destRoot, "run.sh", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if perm&0o100 == 0 {
		t.Errorf("perm = %o, want the executable bit set", perm)
	}
}

func TestVerifySeedSourceAcceptsDaemonOwnedCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	cfg := testConfig()
	cfg.SeedRoot = root
	snap := t.TempDir()
	digest, err := stageSeedSource(cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, snap)
	if err != nil {
		t.Fatalf("stageSeedSource() = %v, want nil", err)
	}
	if _, err := os.Stat(filepath.Join(snap, ".git", "HEAD")); err != nil {
		t.Errorf("snapshot does not carry the checkout: %v", err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(digest) {
		t.Errorf("tree digest = %q, want a sha256 hex digest", digest)
	}
	if again := digestOfDir(t, snap); again != digest {
		t.Errorf("tree digest is not deterministic: %q then %q", digest, again)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if changed == digest {
		t.Error("tree digest is unchanged after altering a file's content")
	}

	script := filepath.Join(dir, "run.sh")
	//nolint:gosec // the pair of modes is the property under test
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plain, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // granting the executable bit is exactly what this asserts is detected
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	executable, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if plain == executable {
		t.Error("tree digest is unchanged after a file gains the executable bit")
	}

	writeGitConfig(t, dir, "[FREESIDE \"transport\"]\n\tRePo = "+testBaseRevision().Repo+
		"\n")
	if _, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	); err != nil {
		t.Errorf("case-varied Git-equivalent binding: stageSeedSource() = %v, want nil", err)
	}

	const ignoredSensitiveText = "inert-sensitive-comment"
	writeGitConfig(t, dir, "# "+ignoredSensitiveText+"\n[core] # "+ignoredSensitiveText+
		"\n\tbare = false\n[freeside \"transport\"]\n\trepo = "+testBaseRevision().Repo+
		"\n; "+ignoredSensitiveText+"\n")
	canonicalSnapshot := t.TempDir()
	canonicalDigest, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, canonicalSnapshot,
	)
	if err != nil {
		t.Fatalf("comment-bearing daemon config: stageSeedSource() = %v, want nil", err)
	}
	canonicalConfig, err := os.ReadFile(filepath.Join(canonicalSnapshot, ".git", "config")) //nolint:gosec // test-owned snapshot path
	if err != nil {
		t.Fatal(err)
	}
	wantConfig := "[core]\n\tbare = false\n[freeside \"transport\"]\n\trepo = " +
		testBaseRevision().Repo + "\n[user]\n\tname = " + seedWorkerGitName +
		"\n\temail = " + seedWorkerGitEmail + "\n"
	if got := string(canonicalConfig); got != wantConfig {
		t.Errorf("canonical git config = %q, want %q", got, wantConfig)
	}
	if strings.Contains(string(canonicalConfig), ignoredSensitiveText) {
		t.Error("canonical git config retained ignored sensitive text")
	}
	if got := digestOfDir(t, canonicalSnapshot); got != canonicalDigest {
		t.Errorf("canonicalized tree digest = %q, observer digest = %q", canonicalDigest, got)
	}
}

func TestStageSeedSourceExcludesOSMetadata(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.SeedRoot = root
	baseline, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}
	metadata := []struct {
		path string
		mode os.FileMode
	}{
		{path: ".DS_Store", mode: 0o600},
		{path: filepath.Join("nested", "._debris"), mode: 0o700},
		{path: filepath.Join("nested", "Icon\r"), mode: 0o600},
	}
	for _, entry := range metadata {
		if err := os.WriteFile(filepath.Join(dir, entry.path), []byte("metadata\n"), entry.mode); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := t.TempDir()
	got, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, snapshot,
	)
	if err != nil {
		t.Fatalf("stage metadata-bearing source: %v", err)
	}
	if got != baseline {
		t.Errorf("metadata changed staged tree digest: got %q, want %q", got, baseline)
	}
	if observed := digestOfDir(t, snapshot); observed != baseline {
		t.Errorf("snapshot digest = %q, want metadata-free %q", observed, baseline)
	}
	for _, entry := range metadata {
		if _, err := os.Lstat(filepath.Join(snapshot, entry.path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("snapshot metadata %q: stat error = %v, want not-exist", entry.path, err)
		}
	}
}

func TestCheckCanonicalSeedWorkspaceClean(t *testing.T) {
	t.Parallel()
	newCheckout := func(t *testing.T) string {
		t.Helper()
		dir := initLiveSeedCheckout(t, t.TempDir())
		if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.txt\ncache/\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("clean\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		commitLiveSeedCheckout(t, dir)
		return dir
	}
	write := func(t *testing.T, dir, path string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte("dirty\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("denylisted debris", func(t *testing.T) {
		dir := newCheckout(t)
		for _, path := range []string{".DS_Store", "._debris", "Icon\r"} {
			write(t, dir, path)
		}
		if err := os.Mkdir(filepath.Join(dir, "cache"), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, dir, filepath.Join("cache", ".DS_Store"))
		if err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, ""); err != nil {
			t.Fatalf("checkCanonicalSeedWorkspaceClean() = %v, want nil", err)
		}
	})
	t.Run("tracked metadata", func(t *testing.T) {
		dir := newCheckout(t)
		write(t, dir, ".DS_Store")
		rungitLive(t, dir, "add", ".DS_Store")
		rungitLive(t, dir, "commit", "-q", "-m", "track metadata")
		err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, "")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if got := err.Error(); !strings.Contains(got, "workspace not clean: .DS_Store") {
			t.Errorf("error = %q, want tracked metadata path", got)
		}
	})
	t.Run("assume unchanged tracked edit", func(t *testing.T) {
		dir := newCheckout(t)
		rungitLive(t, dir, "update-index", "--assume-unchanged", "README.md")
		write(t, dir, "README.md")
		err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, "")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if got := err.Error(); !strings.Contains(got, "workspace not clean: README.md") {
			t.Errorf("error = %q, want assume-unchanged path", got)
		}
	})
	t.Run("case-insensitive config cannot hide a case collision", func(t *testing.T) {
		dir := newCheckout(t)
		tracked, err := os.Stat(filepath.Join(dir, "README.md"))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, "readme.md")
		collision, err := os.Stat(filepath.Join(dir, "readme.md"))
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(tracked, collision) {
			t.Skip("fixture filesystem is case-insensitive")
		}
		rungitLive(t, dir, "config", "core.ignorecase", "true")
		err = checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, "")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if got := err.Error(); !strings.Contains(got, "workspace not clean: readme.md") {
			t.Errorf("error = %q, want case-colliding path", got)
		}
	})
	t.Run("status enumeration is entry bounded", func(t *testing.T) {
		err := checkCanonicalSeedWorkspaceClean(context.Background(), newCheckout(t), 1, "")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if got := err.Error(); !strings.Contains(got, "seed source exceeds the entry budget of 1") {
			t.Errorf("error = %q, want entry-budget refusal", got)
		}
	})
	t.Run("source without git metadata", func(t *testing.T) {
		if err := checkCanonicalSeedWorkspaceClean(context.Background(), t.TempDir(), testConfig().MaxSeedEntries, ""); err != nil {
			t.Fatalf("checkCanonicalSeedWorkspaceClean() = %v, want nil", err)
		}
	})
	t.Run("gitlink is named without nested repository inspection", func(t *testing.T) {
		dir := newCheckout(t)
		head := strings.TrimSpace(rungitLive(t, dir, "rev-parse", "HEAD"))
		rungitLive(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",deps/sub")
		rungitLive(t, dir, "commit", "-q", "-m", "track gitlink")
		nested := filepath.Join(dir, "deps", "sub")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		rungitLive(t, nested, "init", "-q")
		if err := os.WriteFile(
			filepath.Join(nested, ".git", "config"), []byte("[malformed\n"), 0o600,
		); err != nil {
			t.Fatal(err)
		}
		err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, "")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if got := err.Error(); !strings.Contains(got, "workspace not clean: deps/sub") {
			t.Errorf("error = %q, want gitlink path", got)
		}
	})
	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{name: "untracked file", path: "debris.txt", want: "debris.txt"},
		{name: "ignored untracked file", path: "ignored.txt", want: "ignored.txt"},
		{name: "modified tracked file", path: "README.md", want: "README.md"},
		{name: "control character is quoted", path: "line\nbreak", want: `"line\nbreak"`},
		{name: "bidi control is quoted", path: "spoof\u202etxt", want: `"spoof\u202etxt"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := newCheckout(t)
			write(t, dir, tc.path)
			err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, "")
			wantCheckFailure(t, err, CheckWorkspaceSeeding)
			if got := err.Error(); !strings.Contains(got, "workspace not clean: "+tc.want) {
				t.Errorf("error = %q, want named dirty path %q", got, tc.want)
			}
		})
	}
}

func TestStageSeedSourceUsesRootedPaths(t *testing.T) {
	t.Parallel()
	seedRoot := t.TempDir()
	source := writeSeedCheckout(t, seedRoot, testBaseSHA)
	sourceRoot, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer sourceRoot.Close() //nolint:errcheck // test-owned source handle
	components := make([]string, 256)
	for i := range components {
		components[i] = strings.Repeat("x", 15)
	}
	rel := strings.Join(components, "/")
	if len(rel) != 4095 {
		t.Fatalf("fixture path bytes = %d, want 4095", len(rel))
	}
	if err := sourceRoot.MkdirAll(filepath.FromSlash(filepath.Dir(rel)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sourceRoot.WriteFile(filepath.FromSlash(rel), []byte("rooted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.SeedRoot = seedRoot
	snapshot := t.TempDir()
	if _, err := stageSeedSource(cfg, source, testBaseRevision().Repo, testBaseRevision().RepositoryID, snapshot); err != nil {
		t.Fatalf("stage near-limit path: %v", err)
	}
	snapshotRoot, err := os.OpenRoot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshotRoot.Close() //nolint:errcheck // test-owned snapshot handle
	if got, err := snapshotRoot.ReadFile(filepath.FromSlash(rel)); err != nil || string(got) != "rooted\n" {
		t.Fatalf("rooted snapshot file = %q, %v", got, err)
	}
	if runtime.GOOS == "linux" {
		rawDir := string([]byte{'c', 'a', 'f', 0xe9})
		rawPath := rawDir + "/raw.txt"
		if err := sourceRoot.Mkdir(rawDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := sourceRoot.WriteFile(rawPath, []byte("raw\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rawSnapshot := t.TempDir()
		if _, err := stageSeedSource(cfg, source, testBaseRevision().Repo, testBaseRevision().RepositoryID, rawSnapshot); err != nil {
			t.Fatalf("stage raw non-UTF-8 path: %v", err)
		}
		rawRoot, err := os.OpenRoot(rawSnapshot)
		if err != nil {
			t.Fatal(err)
		}
		defer rawRoot.Close() //nolint:errcheck // test-owned snapshot handle
		if got, err := rawRoot.ReadFile(rawPath); err != nil || string(got) != "raw\n" {
			t.Fatalf("raw snapshot file = %q, %v", got, err)
		}
	}
}

func TestVerifySeedSourceAllowsEmptyCommitCandidate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.SeedRoot = root
	if _, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	); err != nil {
		t.Fatalf("empty-commit candidate: stageSeedSource() = %v, want nil", err)
	}
}

func TestVerifySeedSourceFailsClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func(t *testing.T, root string, cfg *Config) string
	}{
		{"unconfigured seed root", func(t *testing.T, root string, cfg *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			cfg.SeedRoot = ""
			return dir
		}},
		{"seed root does not exist", func(t *testing.T, root string, cfg *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			cfg.SeedRoot = filepath.Join(root, "absent")
			return dir
		}},
		{"source does not exist", func(_ *testing.T, root string, _ *Config) string {
			return filepath.Join(root, "absent")
		}},
		{"source is a file", func(t *testing.T, root string, _ *Config) string {
			p := filepath.Join(root, "afile")
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}},
		{"source outside the seed root", func(t *testing.T, root string, cfg *Config) string {
			outside := t.TempDir()
			cfg.SeedRoot = root
			return writeSeedCheckout(t, outside, testBaseSHA)
		}},
		{"source symlinked out of the seed root", func(t *testing.T, root string, cfg *Config) string {
			outside := t.TempDir()
			real := writeSeedCheckout(t, outside, testBaseSHA)
			link := filepath.Join(root, "checkout")
			if err := os.Symlink(real, link); err != nil {
				t.Fatal(err)
			}
			cfg.SeedRoot = root
			return link
		}},
		{"tree contains a symlink", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.Symlink(filepath.Join(dir, "README.md"), filepath.Join(dir, "link.md")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"tree contains a dangling symlink", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.Symlink(filepath.Join(dir, "absent"), filepath.Join(dir, "dangling")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"tree contains an OS metadata directory", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.Mkdir(filepath.Join(dir, ".DS_Store"), 0o700); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"tree contains a non-metadata carriage return path", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.WriteFile(filepath.Join(dir, "ordinary\r"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"tree exceeds the entry budget", func(t *testing.T, root string, cfg *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			cfg.MaxSeedEntries = 2
			return dir
		}},
		{"tree exceeds the byte budget", func(t *testing.T, root string, cfg *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			cfg.MaxSeedBytes = 1
			return dir
		}},
		{"tree contains a non-regular file", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			fifo := filepath.Join(dir, "pipe")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Skipf("mkfifo unsupported here: %v", err)
			}
			return dir
		}},
		{"bound to a different repository", func(t *testing.T, root string, _ *Config) string {
			return writeSeedCheckoutFor(t, root, testBaseSHA, "example/fork", testBaseRevision().RepositoryID)
		}},
		{"no repository binding", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, "[core]\n\tbare = false\n")
			return dir
		}},
		{"no git config at all", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.Remove(filepath.Join(dir, ".git", "config")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"git config redirects through a common directory", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.WriteFile(filepath.Join(dir, ".git", "commondir"), []byte("common\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"git config carries a worktree-local file", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.WriteFile(filepath.Join(dir, ".git", "config.worktree"), []byte("[core]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"config carries an include", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, "[include]\n\tpath = other\n"+seedBindingConfig(testBaseRevision().Repo))
			return dir
		}},
		{"config carries an HTTP authorization header", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[http]\n\textraHeader = authorization: inert-test-value\n")
			return dir
		}},
		{"config carries a credential helper", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[credential]\n\thelper = inert-test-helper\n")
			return dir
		}},
		{"config carries a caller-supplied identity", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[user]\n\tname = Untrusted Worker\n\temail = untrusted@example.invalid\n")
			return dir
		}},
		{"config carries a URL rewrite", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[url \"https://example.invalid/\"]\n\tinsteadOf = https://github.com/\n")
			return dir
		}},
		{"config carries an unknown core key", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[core]\n\thooksPath = /tmp/inert-test-hooks\n")
			return dir
		}},
		{"config carries a non-daemon value under an allowed key", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, "[core]\n\tbare = inert-sensitive-test-value\n"+
				"[freeside \"transport\"]\n\trepo = "+testBaseRevision().Repo+"\n")
			return dir
		}},
		{"config carries ignored text after an allowed value", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, "[core]\n\tbare = false # inert-sensitive-test-value\n"+
				"[freeside \"transport\"]\n\trepo = "+testBaseRevision().Repo+"\n")
			return dir
		}},
		{"config redirects the worktree", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[core]\n\tworktree = /tmp/inert-test-worktree\n")
			return dir
		}},
		{"binding repeated with conflicting values", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[freeside \"transport\"]\n\trepo = example/fork\n")
			return dir
		}},
		{"binding repeated under case-varied section", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[FREESIDE \"transport\"]\n\trepo = example/fork\n")
			return dir
		}},
		{"binding repeated under deprecated dotted section", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[FREESIDE.TRANSPORT]\n\trepo = example/fork\n")
			return dir
		}},
		{"binding repeated under escaped subsection alias", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[freeside \"trans\\port\"]\n\trepo = example/fork\n")
			return dir
		}},
		{"unrelated escaped subsection is refused", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[other \"sub\\section\"]\n\tvalue = ignored\n")
			return dir
		}},
		{"binding repeated as an implicit boolean", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, seedBindingConfig(testBaseRevision().Repo)+
				"\n[freeside \"transport\"]\n\trepo\n")
			return dir
		}},
		{"bound to a different canonical repository id", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.WriteFile(
				filepath.Join(dir, filepath.FromSlash(seedRepoBindingIDPath)),
				[]byte(strconv.FormatInt(testBaseRevision().RepositoryID+1, 10)+"\n"),
				0o600,
			); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"canonical repository id omitted", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(seedRepoBindingIDPath))); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"canonical repository id carries multiple values", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.WriteFile(
				filepath.Join(dir, filepath.FromSlash(seedRepoBindingIDPath)),
				[]byte("42\n43\n"),
				0o600,
			); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"binding under a differently cased subsection", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, "[freeside \"Transport\"]\n\trepo = "+testBaseRevision().Repo+"\n")
			return dir
		}},
		{"binding commented out", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			writeGitConfig(t, dir, "[freeside \"transport\"]\n\t# repo = "+testBaseRevision().Repo+"\n")
			return dir
		}},
		{"no git head", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.Remove(filepath.Join(dir, ".git", "HEAD")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"git head is a directory", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			head := filepath.Join(dir, ".git", "HEAD")
			if err := os.Remove(head); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(head, 0o700); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		{"git head exceeds the observer input bound", func(t *testing.T, root string, _ *Config) string {
			dir := writeSeedCheckout(t, root, testBaseSHA)
			if err := os.WriteFile(
				filepath.Join(dir, ".git", "HEAD"),
				[]byte(strings.Repeat("a", maxGitHeadBytes+1)),
				0o600,
			); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := testConfig()
			cfg.SeedRoot = root
			dir := tc.build(t, root, &cfg)
			digest, err := stageSeedSource(
				cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
			)
			wantCheckFailure(t, err, CheckWorkspaceSeeding)
			if digest != "" {
				t.Errorf("rejected source still yielded a digest %q", digest)
			}
		})
	}
}

func TestVerifySeedSourceDoesNotEchoRejectedGitConfig(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root
	dir := writeSeedCheckout(t, root, testBaseSHA)
	const (
		rejectedKey   = "bare"
		rejectedValue = "authorization: inert-sensitive-test-value"
	)
	writeGitConfig(t, dir, "[core]\n\t"+rejectedKey+" = "+rejectedValue+
		"\n[freeside \"transport\"]\n\trepo = "+testBaseRevision().Repo+"\n")

	_, err := stageSeedSource(
		cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir(),
	)
	wantCheckFailure(t, err, CheckWorkspaceSeeding)
	if strings.Contains(err.Error(), rejectedKey) || strings.Contains(err.Error(), rejectedValue) {
		t.Errorf("rejected Git config leaked its key or value in the error: %v", err)
	}
}

func TestVerifyBaseProofRequiresEachExtraExpectationExactlyAsDeclared(t *testing.T) {
	t.Parallel()
	const nonce = "0123456789abcdef0123456789abcdef"
	const tree = "feedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedface"
	base := "nonce=" + nonce + "\ngit_dir=present\nhead_detached=yes\nbase_sha=" + testBaseSHA +
		"\nworktree=clean\ngit_replacements=absent\nirregular=absent\ntree_sha256=" + tree + "\n"
	extra := map[string]string{"review_probe": "ok"}
	if _, err := verifyBaseProof([]byte(base+"review_probe=ok\n"), nonce, tree, extra); err != nil {
		t.Fatalf("proof with its extra expectation: %v, want nil", err)
	}
	for name, proof := range map[string]string{
		"omitted":  base,
		"mismatch": base + "review_probe=no\n",
		"repeated": base + "review_probe=ok\nreview_probe=ok\n",
	} {
		_, err := verifyBaseProof([]byte(proof), nonce, tree, extra)
		var cf *ConformanceFailure
		if !errors.As(err, &cf) || cf.Check != CheckObservedBaseIdentity {
			t.Errorf("%s extra: verifyBaseProof = %v, want an %s failure", name, err, CheckObservedBaseIdentity)
		}
	}
	if _, err := verifyBaseProof([]byte(base+"review_probe=ok\n"), nonce, tree, nil); err == nil {
		t.Error("extra key accepted under the base contract")
	}
}

func seedClaimsSourceBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func seedClaimsStage(t *testing.T, cfg Config, dir string) (string, error) {
	t.Helper()
	return stageSeedSource(cfg, dir, testBaseRevision().Repo, testBaseRevision().RepositoryID, t.TempDir())
}

func seedClaimsReason(t *testing.T, err error) string {
	t.Helper()
	var failure *ConformanceFailure
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v, want a ConformanceFailure", err)
	}
	return failure.Reason
}

func TestStageSeedSourceRefusesCanonicalConfigGrowthPastTheRemainingBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := writeSeedCheckout(t, root, testBaseSHA)
	cfg := testConfig()
	cfg.SeedRoot = root
	cfg.MaxSeedBytes = seedClaimsSourceBytes(t, dir)
	_, err := seedClaimsStage(t, cfg, dir)
	if got := seedClaimsReason(t, err); got != seedConfigOverBudgetReason {
		t.Fatalf("reason = %q, want %q", got, seedConfigOverBudgetReason)
	}
}

func TestCheckCanonicalSeedWorkspaceCleanNamesASkipWorktreeEdit(t *testing.T) {
	t.Parallel()
	dir := initLiveSeedCheckout(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitLiveSeedCheckout(t, dir)
	rungitLive(t, dir, "update-index", "--skip-worktree", "README.md")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkCanonicalSeedWorkspaceClean(context.Background(), dir, testConfig().MaxSeedEntries, "")
	if got := seedClaimsReason(t, err); got != "workspace not clean: README.md" {
		t.Errorf("reason = %q, want the skip-worktree path named", got)
	}
}

func TestHandoffBaseMismatchEchoesNeitherBase(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	observed := strings.Repeat("b", 40)
	root := t.TempDir()
	hs.Seed.SourceDir = writeSeedCheckout(t, root, observed)
	fx.cfg.SeedRoot = root
	_, err := fx.backend(t).Handoff(context.Background(), hs)
	wantCheckFailure(t, err, CheckObservedBaseIdentity)
	if strings.Contains(err.Error(), observed) || strings.Contains(err.Error(), hs.Seed.Base.BaseSHA) {
		t.Fatalf("base mismatch echoed a base: %v", err)
	}
}

type seedClaimsFailingCopyRuntime struct{ stubRuntime }

func (seedClaimsFailingCopyRuntime) CopyIntoContainer(context.Context, string, string, string) error {
	return errors.New("copy refused")
}

func TestCopyIntoSeederFailureNamesTheDestinationAndNeverTheHostSource(t *testing.T) {
	t.Parallel()
	hostDir := filepath.Join(t.TempDir(), "host-source-checkout")
	ops := runtimeOps{rt: seedClaimsFailingCopyRuntime{}, cfg: runtimeOpsConfig{SeedTimeout: time.Minute}}
	err := ops.copyIntoSeeder(context.Background(), "seeder", hostDir, "/stage")
	reason := seedClaimsReason(t, err)
	if !strings.Contains(reason, "/stage") || strings.Contains(err.Error(), hostDir) {
		t.Fatalf("copy failure = %q, want the destination /stage named and the host source %q absent", err, hostDir)
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	hs := fx.seed(t)
	names := namesFor(hs.RunID)
	var baseDir string
	verifiedStillPresent := false
	fx.rt.onExport = func(id string, _ io.Writer) error {
		if id != names.Observer {
			return nil
		}
		matches, err := filepath.Glob(filepath.Join(fx.scratchRoot, "freeside-handoff-"+hs.RunID+"-base-*"))
		if err != nil {
			return fmt.Errorf("glob base proof archive dir: %w", err)
		}
		if len(matches) != 1 {
			return fmt.Errorf("base proof archive dirs = %q; want one", matches)
		}
		baseDir = matches[0]
		t.Cleanup(func() { _ = os.Chmod(baseDir, 0o700) }) //nolint:gosec // test-owned directory
		return os.Chmod(baseDir, 0o500)                    //nolint:gosec // test-owned directory
	}
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id != names.Observer {
			return false, nil
		}
		if baseDir == "" {
			return false, errors.New("observer export did not capture base proof archive dir")
		}
		if _, err := os.Stat(baseDir); err != nil {
			return false, fmt.Errorf("base proof archive dir missing before teardown retry: %w", err)
		}
		verifiedStillPresent = true
		if err := os.Chmod(baseDir, 0o700); err != nil { //nolint:gosec // test-owned directory
			return false, err
		}
		return false, nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if !verifiedStillPresent {
		t.Fatal("observer delete hook never verified the failed first removal")
	}
	if _, err := os.Stat(baseDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("os.Stat(%q) after Handoff = %v, want os.ErrNotExist", baseDir, err)
	}
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestPrepareCodexReviewWorkspaceTeardownRemovesBaseProofDirWhenReadBaseProofRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	seedSpec := fx.seed(t)
	backend := fx.codexReviewLifecycle(t)
	const runID = "review-base-teardown"
	names := namesFor(runID)
	var baseDir string
	verifiedStillPresent := false
	fx.rt.onExport = func(id string, _ io.Writer) error {
		if id != names.Observer {
			return nil
		}
		matches, err := filepath.Glob(filepath.Join(fx.scratchRoot, "freeside-handoff-"+runID+"-base-*"))
		if err != nil {
			return fmt.Errorf("glob base proof archive dir: %w", err)
		}
		if len(matches) != 1 {
			return fmt.Errorf("base proof archive dirs = %q; want one", matches)
		}
		baseDir = matches[0]
		t.Cleanup(func() { _ = os.Chmod(baseDir, 0o700) }) //nolint:gosec // test-owned directory
		return os.Chmod(baseDir, 0o500)                    //nolint:gosec // test-owned directory
	}
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id != names.Observer {
			return false, nil
		}
		if baseDir == "" {
			return false, errors.New("observer export did not capture base proof archive dir")
		}
		if _, err := os.Stat(baseDir); err != nil {
			return false, fmt.Errorf("base proof archive dir missing before teardown retry: %w", err)
		}
		verifiedStillPresent = true
		if err := os.Chmod(baseDir, 0o700); err != nil { //nolint:gosec // test-owned directory
			return false, err
		}
		return false, nil
	}
	if _, err := backend.PrepareCodexReviewWorkspace(
		t.Context(), &fakeCodexReviewJournal{}, runID, seedSpec.Seed.SourceDir, seedSpec.Seed.Base, 64,
	); err != nil {
		t.Fatalf("PrepareCodexReviewWorkspace = %v", err)
	}
	if !verifiedStillPresent {
		t.Fatal("observer delete hook never verified the failed first removal")
	}
	if _, err := os.Stat(baseDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("os.Stat(%q) after PrepareCodexReviewWorkspace = %v, want os.ErrNotExist", baseDir, err)
	}
}

func TestHandoffNamesTheWorkspaceVolumeWhenTheCanonicalConfigOutgrowsIt(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	hs.WorkspaceSizeMB = 1
	filler := (int64(1) << 20) - seedClaimsSourceBytes(t, hs.Seed.SourceDir)
	if err := os.WriteFile(filepath.Join(hs.Seed.SourceDir, "filler.bin"), bytes.Repeat([]byte("x"), int(filler)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := fx.backend(t).Handoff(context.Background(), hs)
	if got := seedClaimsReason(t, err); got != "seed source exceeds the 1 MiB workspace volume" {
		t.Fatalf("reason = %q, want the 1 MiB workspace volume named", got)
	}
}

func TestStageSeedSourceGivesEveryUnopenableSourceTheSameReasonAndALexicalEscapeItsOwn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root

	outside := writeSeedCheckout(t, t.TempDir(), testBaseSHA)
	_, err := seedClaimsStage(t, cfg, outside)
	if got := seedClaimsReason(t, err); got != "seed source does not resolve under the daemon's seed root" {
		t.Errorf("lexically outside: reason = %q", got)
	}

	escaping := filepath.Join(root, "escaping")
	if err := os.Symlink(outside, escaping); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "afile")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const unopenable = "seed source could not be opened under the daemon's seed root"
	for name, source := range map[string]string{
		"symlink escaping the anchor": escaping,
		"absent":                      filepath.Join(root, "absent"),
		"not a directory":             file,
	} {
		_, err := seedClaimsStage(t, cfg, source)
		if got := seedClaimsReason(t, err); got != unopenable {
			t.Errorf("%s: reason = %q, want %q", name, got, unopenable)
		}
	}
}

func TestStageSeedSourceNamesASymlinkSeparatelyFromOtherIrregularEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root
	dir := writeSeedCheckout(t, root, testBaseSHA)
	if err := os.Symlink("README.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	_, err := seedClaimsStage(t, cfg, dir)
	if got := seedClaimsReason(t, err); got != "seed source contains a symbolic link" {
		t.Errorf("symlink: reason = %q", got)
	}

	fifoRoot := t.TempDir()
	cfg.SeedRoot = fifoRoot
	fifoDir := writeSeedCheckout(t, fifoRoot, testBaseSHA)
	if err := syscall.Mkfifo(filepath.Join(fifoDir, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported here: %v", err)
	}
	_, err = seedClaimsStage(t, cfg, fifoDir)
	if got := seedClaimsReason(t, err); got != "seed source contains a non-regular file" {
		t.Errorf("fifo: reason = %q", got)
	}
}

func TestStageSeedSourceDigestsAnEmptyDirectoryButNotDirectoryModes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig()
	cfg.SeedRoot = root
	dir := writeSeedCheckout(t, root, testBaseSHA)
	baseline, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	injected := filepath.Join(dir, ".git", "rebase-apply")
	if err := os.Mkdir(injected, 0o700); err != nil {
		t.Fatal(err)
	}
	withEmpty, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if withEmpty == baseline {
		t.Error("an injected empty directory left the tree digest unchanged")
	}
	if err := os.Chmod(injected, 0o750); err != nil { //nolint:gosec // a directory mode change is the property under test
		t.Fatal(err)
	}
	rechmodded, err := seedClaimsStage(t, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if rechmodded != withEmpty {
		t.Error("a directory mode change changed the tree digest; git does not track directory modes")
	}
}

func TestHandoffCopiesThePrivateCanonicalSnapshotIntoTheSeederNeverTheCallersCheckout(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	names := namesFor(hs.RunID)
	var staged []string
	fx.rt.onCopyIntoContainer = func(id, hostDir, targetDir string) error {
		if id != names.Seeder || targetDir != fx.cfg.SeedStageDir {
			return nil
		}
		staged = append(staged, hostDir)
		config, err := os.ReadFile(filepath.Join(hostDir, ".git", "config")) //nolint:gosec // the staged snapshot under the test's temp root
		if err != nil || !bytes.Contains(config, []byte("[user]\n")) {
			t.Errorf("staged config = %q, %v; want the canonical snapshot config", config, err)
		}
		return nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if len(staged) != 1 || staged[0] == hs.Seed.SourceDir {
		t.Fatalf("staged %q, want one copy of a snapshot other than the caller's %q", staged, hs.Seed.SourceDir)
	}
}

func TestCopySeedFileStopsWritingOneBytePastTheBudget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), bytes.Repeat([]byte("x"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close() //nolint:errcheck // read-only handle
	destDir := t.TempDir()
	destination, err := os.OpenRoot(destDir)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close() //nolint:errcheck // test-owned destination handle
	_, _, _, err = copySeedFile(source, destination, "big.bin", 10)
	if got := seedClaimsReason(t, err); got != seedOverBudgetReason {
		t.Fatalf("reason = %q, want %q", got, seedOverBudgetReason)
	}
	info, err := os.Stat(filepath.Join(destDir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 11 {
		t.Fatalf("snapshot holds %d bytes, want the 10-byte budget plus the one byte that proves it over", info.Size())
	}
}

func TestCopyIntoSeederEndsAWedgedCopyAtItsOwnSeedTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ops := runtimeOps{rt: seedClaimsWedgedCopyRuntime{}, cfg: runtimeOpsConfig{SeedTimeout: time.Minute}}
		start := time.Now()
		err := ops.copyIntoSeeder(context.Background(), "seeder", t.TempDir(), "/stage")
		wantCheckFailure(t, err, CheckWorkspaceSeeding)
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Fatalf("copy ended after %s, want the one-minute seed timeout", elapsed)
		}
	})
}

type seedClaimsWedgedCopyRuntime struct{ stubRuntime }

func (seedClaimsWedgedCopyRuntime) CopyIntoContainer(ctx context.Context, _, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffRemovesTheBaseProofArchiveBeforeTheWriterIsCreated(t *testing.T) {
	fx := newHandoffFixture(t)
	fx.isolateScratch(t)
	hs := fx.seed(t)
	names := namesFor(hs.RunID)
	checked := false
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name != names.Agent {
			return nil
		}
		checked = true
		left, err := filepath.Glob(filepath.Join(fx.scratchRoot, "freeside-handoff-"+hs.RunID+"-base-*"))
		if err != nil || len(left) != 0 {
			t.Errorf("base proof archive dirs at writer create = %q, %v; want none", left, err)
		}
		return nil
	}
	res, err := fx.backend(t).Handoff(context.Background(), hs)
	if res != nil {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	if err != nil {
		t.Fatalf("Handoff = %v", err)
	}
	if !checked {
		t.Fatal("the writer was never created")
	}
}
