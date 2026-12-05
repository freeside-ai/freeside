package gitrun

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func TestBaseline(t *testing.T) {
	want := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "protocol.allow=never",
		"-c", "core.protectHFS=true",
		"-c", "core.protectNTFS=true",
		"-c", "maintenance.auto=false",
		"-c", "gc.auto=0",
	}
	got := Baseline()
	if !slices.Equal(got, want) {
		t.Fatalf("Baseline = %q, want %q", got, want)
	}
	got[0] = "changed"
	if fresh := Baseline(); !slices.Equal(fresh, want) {
		t.Fatalf("Baseline reused caller-mutable storage: %q", fresh)
	}
}

func TestTransportBaselineExtendsBaseline(t *testing.T) {
	wantExtra := []string{
		"-c", "protocol.https.allow=always",
		"-c", "credential.helper=",
		"-c", "http.followRedirects=false",
		"-c", "push.followTags=false",
		"-c", "fetch.recurseSubmodules=false",
		"-c", "transfer.fsckObjects=true",
	}
	base := Baseline()
	got := TransportBaseline("https")
	if !slices.Equal(got[:len(base)], base) || !slices.Equal(got[len(base):], wantExtra) {
		t.Fatalf("TransportBaseline = %q, want prefix %q plus %q", got, base, wantExtra)
	}
	got[0] = "changed"
	if fresh := TransportBaseline("https"); fresh[0] != "-c" {
		t.Fatalf("TransportBaseline reused caller-mutable storage: %q", fresh)
	}
}

func TestGitErrorPreservesCallerClassAndCause(t *testing.T) {
	class := errors.New("class")
	cause := errors.New("cause")
	err := &GitError{
		Args: []string{"rev-parse", "HEAD"}, Stderr: " failure\n",
		Class: class, Err: cause,
	}
	if !errors.Is(err, class) || !errors.Is(err, cause) {
		t.Fatalf("errors.Is = class:%v cause:%v", errors.Is(err, class), errors.Is(err, cause))
	}
	if got := err.Error(); got != "git rev-parse HEAD: cause: failure" {
		t.Fatalf("Error = %q", got)
	}
}

func TestRunnerPrependsBaselineAndExtras(t *testing.T) {
	scratch := t.TempDir()
	gitPath := filepath.Join(scratch, "record-git")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	execfixture.Write(t, gitPath, []byte(script), 0o700)
	extra := []string{"-c", "core.autocrlf=false"}
	runner, err := New(Options{GitPath: gitPath, Scratch: scratch, ConfigExtra: extra})
	if err != nil {
		t.Fatal(err)
	}
	want := append(Baseline(), extra...)
	want = append(want, "rev-parse", "HEAD")
	assertOutput := func(name string, output []byte) {
		t.Helper()
		got := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
		if !slices.Equal(got, want) {
			t.Fatalf("%s argv = %q, want %q", name, got, want)
		}
	}
	out, err := runner.Run(t.Context(), nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	assertOutput("Run", out)
	var streamed bytes.Buffer
	if err := runner.RunTo(t.Context(), nil, &streamed, "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}
	assertOutput("RunTo", streamed.Bytes())
}

func TestRunnerFailureUsesCallerClass(t *testing.T) {
	scratch := t.TempDir()
	gitPath := filepath.Join(scratch, "fail-git")
	execfixture.Write(t, gitPath, []byte("#!/bin/sh\nprintf 'rejected\\n' >&2\nexit 7\n"), 0o700)
	class := errors.New("package plumbing failed")
	runner, err := New(Options{GitPath: gitPath, Scratch: scratch, Class: class})
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.Run(t.Context(), nil, "rev-parse", "HEAD")
	if !errors.Is(err, class) {
		t.Fatalf("Run error = %v, want class %v", err, class)
	}
	var gitErr *GitError
	if !errors.As(err, &gitErr) || gitErr.Stderr != "rejected\n" ||
		!slices.Equal(gitErr.Args, []string{"rev-parse", "HEAD"}) {
		t.Fatalf("Run error = %#v", err)
	}
}

func TestRunnerKeepsBaseEnvironmentBesideExtras(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(scratch, "inherited-git-dir"))
	gitPath := filepath.Join(scratch, "env-git")
	execfixture.Write(t, gitPath, []byte("#!/bin/sh\nenv\n"), 0o700)
	runner, err := New(Options{GitPath: gitPath, Scratch: scratch, EnvExtra: []string{"FREESIDE_LANE_PIN=1"}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runner.Run(t.Context(), nil, "version")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(out), "\n")
	for _, want := range []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"HOME=" + filepath.Join(scratch, "home"),
		"FREESIDE_LANE_PIN=1",
	} {
		if !slices.Contains(got, want) {
			t.Fatalf("git environment lacks %q:\n%s", want, out)
		}
	}
	for _, line := range got {
		if strings.HasPrefix(line, "GIT_DIR=") {
			t.Fatalf("git environment inherited %q:\n%s", line, out)
		}
	}
}

func TestRunnerReadsObjectsPastReplaceRefs(t *testing.T) {
	repo := newObjectRepo(t)
	substitute := fixtureGit(t, repo.dir, []byte("substituted\n"), "hash-object", "-w", "--stdin")
	fixtureGit(t, repo.dir, nil, "replace", repo.blob, substitute)
	if got := fixtureGit(t, repo.dir, nil, "cat-file", "-p", repo.blob); got != "substituted" {
		t.Fatalf("fixture replace ref not in force: %q", got)
	}
	out, err := pinnedRunner(t, "git", repo.dir).Run(t.Context(), nil, "cat-file", "-p", repo.blob)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello\n" {
		t.Fatalf("cat-file %s = %q, want the unsubstituted blob", repo.blob, out)
	}
}

func TestPinCheckoutBindsGitDirAndScratchIndex(t *testing.T) {
	repo := newObjectRepo(t)
	scratch := t.TempDir()
	runner, err := New(Options{Scratch: scratch, Class: errTestClass})
	if err != nil {
		t.Fatal(err)
	}
	format, err := runner.PinCheckout(t.Context(), repo.dir)
	if err != nil {
		t.Fatal(err)
	}
	if format != "sha1" {
		t.Fatalf("PinCheckout format = %q, want sha1", format)
	}
	checkoutIndex, err := os.ReadFile(filepath.Join(repo.dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(t.Context(), nil, "read-tree", "--empty"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(scratch, "index")); err != nil {
		t.Fatalf("read-tree wrote no scratch index: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(repo.dir, ".git", "index"))
	if err != nil || !bytes.Equal(after, checkoutIndex) {
		t.Fatalf("read-tree changed the checkout's index: %v", err)
	}
}
