package gitrun_test

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const maxSeedEntries = 100_000

func rungitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", args...) //nolint:gosec // fixed args, test-owned dir
	cmd.Dir = dir
	cmd.Env = append(
		gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.excludesFile",
		"GIT_CONFIG_VALUE_0="+os.DevNull,
		"GIT_AUTHOR_NAME=fixture",
		"GIT_AUTHOR_EMAIL=fixture@test.invalid",
		"GIT_COMMITTER_NAME=fixture",
		"GIT_COMMITTER_EMAIL=fixture@test.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func initSeedCheckout(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "checkout")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rungitFixture(t, dir, "init", "-q")
	return dir
}

func commitSeedCheckout(t *testing.T, dir string) {
	t.Helper()
	rungitFixture(t, dir, "add", "--all")
	rungitFixture(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	rungitFixture(t, dir, "checkout", "--detach", "-q", "HEAD")
}

func wantSeedingFailure(t *testing.T, err error) string {
	t.Helper()
	var failure *runnerio.ConformanceFailure
	if !errors.As(err, &failure) || failure.Check != runnerio.CheckWorkspaceSeeding {
		t.Fatalf("error = %v, want a workspace-seeding failure", err)
	}
	return failure.Reason
}

func TestCheckCanonicalSeedWorkspaceClean(t *testing.T) {
	t.Parallel()
	newCheckout := func(t *testing.T) string {
		t.Helper()
		dir := initSeedCheckout(t)
		if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.txt\ncache/\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("clean\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		commitSeedCheckout(t, dir)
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
		if err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, ""); err != nil {
			t.Fatalf("CheckCanonicalSeedWorkspaceCleanIn() = %v, want nil", err)
		}
	})
	t.Run("tracked metadata", func(t *testing.T) {
		dir := newCheckout(t)
		write(t, dir, ".DS_Store")
		rungitFixture(t, dir, "add", ".DS_Store")
		rungitFixture(t, dir, "commit", "-q", "-m", "track metadata")
		err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, "")
		wantSeedingFailure(t, err)
		if got := err.Error(); !strings.Contains(got, "workspace not clean: .DS_Store") {
			t.Errorf("error = %q, want tracked metadata path", got)
		}
	})
	t.Run("assume unchanged tracked edit", func(t *testing.T) {
		dir := newCheckout(t)
		rungitFixture(t, dir, "update-index", "--assume-unchanged", "README.md")
		write(t, dir, "README.md")
		err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, "")
		wantSeedingFailure(t, err)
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
		rungitFixture(t, dir, "config", "core.ignorecase", "true")
		err = gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, "")
		wantSeedingFailure(t, err)
		if got := err.Error(); !strings.Contains(got, "workspace not clean: readme.md") {
			t.Errorf("error = %q, want case-colliding path", got)
		}
	})
	t.Run("status enumeration is entry bounded", func(t *testing.T) {
		err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), newCheckout(t), 1, "")
		wantSeedingFailure(t, err)
		if got := err.Error(); !strings.Contains(got, "seed source exceeds the entry budget of 1") {
			t.Errorf("error = %q, want entry-budget refusal", got)
		}
	})
	t.Run("source without git metadata", func(t *testing.T) {
		if err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), t.TempDir(), maxSeedEntries, ""); err != nil {
			t.Fatalf("CheckCanonicalSeedWorkspaceCleanIn() = %v, want nil", err)
		}
	})
	t.Run("gitlink is named without nested repository inspection", func(t *testing.T) {
		dir := newCheckout(t)
		head := strings.TrimSpace(rungitFixture(t, dir, "rev-parse", "HEAD"))
		rungitFixture(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",deps/sub")
		rungitFixture(t, dir, "commit", "-q", "-m", "track gitlink")
		nested := filepath.Join(dir, "deps", "sub")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		rungitFixture(t, nested, "init", "-q")
		if err := os.WriteFile(
			filepath.Join(nested, ".git", "config"), []byte("[malformed\n"), 0o600,
		); err != nil {
			t.Fatal(err)
		}
		err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, "")
		wantSeedingFailure(t, err)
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
			err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, "")
			wantSeedingFailure(t, err)
			if got := err.Error(); !strings.Contains(got, "workspace not clean: "+tc.want) {
				t.Errorf("error = %q, want named dirty path %q", got, tc.want)
			}
		})
	}
}

func TestCheckCanonicalSeedWorkspaceCleanNamesASkipWorktreeEdit(t *testing.T) {
	t.Parallel()
	dir := initSeedCheckout(t)
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitSeedCheckout(t, dir)
	rungitFixture(t, dir, "update-index", "--skip-worktree", "README.md")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := gitrun.CheckCanonicalSeedWorkspaceCleanIn(context.Background(), dir, maxSeedEntries, "")
	if got := wantSeedingFailure(t, err); got != "workspace not clean: README.md" {
		t.Errorf("reason = %q, want the skip-worktree path named", got)
	}
}
