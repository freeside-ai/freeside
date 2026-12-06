package ward

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

// The probe is a shell program, so its meaning is whatever Git and sh make of
// it. This runs it against a real checkout outside the sandbox wrapper: a head
// written on a base, and another commit on that base.
func TestCodexReviewAccessProbeBindsTheWorkspaceCommit(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		return strings.TrimSpace(rungitLive(t, root, args...))
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("README.md", "start\n")
	git("add", "--all")
	git("commit", "-q", "-m", "start")
	start := git("rev-parse", "HEAD")
	write("feature.txt", "head\n")
	git("add", "--all")
	git("commit", "-q", "-m", "head")
	head := git("rev-parse", "HEAD")
	git("checkout", "-q", "--detach", start)
	write("README.md", "advanced\n")
	git("add", "--all")
	git("commit", "-q", "-m", "advanced base")
	other := git("rev-parse", "HEAD")
	absent := strings.Repeat("f", 40)

	for _, tc := range []struct {
		name       string
		checkout   string
		base, head string
		wantReport string
	}{
		{
			name: "head workspace", checkout: head, base: start, head: head,
			wantReport: "freeside-review-access-v1 base=" + start + " head=" + head + " cwd=" + root,
		},
		{name: "head requested, workspace at another commit", checkout: other, base: start, head: head},
		{name: "absent head", checkout: head, base: start, head: absent},
		{name: "absent base", checkout: head, base: absent, head: head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git("checkout", "-q", "--detach", tc.checkout)
			cmd := osexec.Command( //nolint:gosec // generated probe, test-owned checkout
				"sh", "-c", codexReviewAccessProbe(root, tc.base, tc.head))
			cmd.Dir = root
			cmd.Env = append(scrubbedLiveGitEnv(),
				"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
			out, err := cmd.CombinedOutput()
			if tc.wantReport == "" {
				if err == nil {
					t.Fatalf("probe accepted a workspace it must refuse:\n%s", out)
				}
				return
			}
			if err != nil || strings.TrimSpace(string(out)) != tc.wantReport {
				t.Fatalf("probe = %v, %q; want %q", err, out, tc.wantReport)
			}
		})
	}
}

func TestCodexReviewAccessProbeFailsWhenTheDiffCannotBeRead(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		return strings.TrimSpace(rungitLive(t, root, args...))
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("start\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("add", "--all")
	git("commit", "-q", "-m", "start")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "feature.txt"), []byte("head\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "--all")
	git("commit", "-q", "-m", "head")
	head := git("rev-parse", "HEAD")
	realGit, err := osexec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	execfixture.Write(t, filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+
		"if [ \"$1\" = --no-pager ] && [ \"$2\" = diff ]; then echo 'fatal: unreadable object' >&2; exit 128; fi\n"+
		"exec "+shellQuote(realGit)+" \"$@\"\n"), 0o700)
	cmd := osexec.Command( //nolint:gosec // generated probe, test-owned checkout
		"sh", "-c", codexReviewAccessProbe(root, base, head))
	cmd.Dir = root
	cmd.Env = append(scrubbedLiveGitEnv(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("probe passed although the reviewed diff could not be read:\n%s", out)
	}
}
