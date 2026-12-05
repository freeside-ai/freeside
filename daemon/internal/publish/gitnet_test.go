package publish

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
)

func TestNetRunnerArgvStartsWithTransportBaseline(t *testing.T) {
	t.Parallel()
	r := &netRunner{scheme: "https"}
	args := []string{"fetch", "origin", "main"}
	want := append(gitrun.TransportBaseline("https"), args...)
	if got := r.argv(args...); !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestClassifyTransportFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		stdout, stderr string
		want           TransportRefusal
	}{
		{
			name:   "create-only lease refused",
			stdout: "!\t0123:refs/heads/b\t[rejected] (stale info)",
			want:   RefusalStaleLease,
		},
		{
			name:   "non-fast-forward",
			stderr: "hint: Updates were rejected because the tip is behind (non-fast-forward)",
			want:   RefusalNonFastForward,
		},
		{
			name:   "credential prompt suppressed",
			stderr: "fatal: could not read Username for 'https://github.com': terminal prompts disabled",
			want:   RefusalAuth,
		},
		{
			name:   "http auth rejected",
			stderr: "fatal: unable to access 'https://github.com/o/r.git/': The requested URL returned error: 403",
			want:   RefusalAuth,
		},
		{
			// Missing-ref is never read out of prose: FetchBase asks
			// ls-remote instead, so a remote that writes this line
			// cannot manufacture a definitive base-drift verdict.
			name:   "forged missing-ref prose",
			stderr: "fatal: couldn't find remote ref refs/heads/missing",
			want:   RefusalUnknown,
		},
		{
			name:   "anything else",
			stderr: "fatal: the remote end hung up unexpectedly",
			want:   RefusalUnknown,
		},
		{
			// A hostile remote's hook output lands on stderr as
			// "remote:" lines; it must not be able to forge the class
			// that gates the converged-or-conflict re-observation.
			name:   "forged stale info on stderr",
			stderr: "remote: totally legit [rejected] (stale info)",
			want:   RefusalUnknown,
		},
		{
			name:   "stale info outside a porcelain rejection line",
			stdout: "some stale info narrative",
			want:   RefusalUnknown,
		},
	}
	for _, tc := range cases {
		if got := classifyTransportFailure([]byte(tc.stdout), []byte(tc.stderr)); got != tc.want {
			t.Errorf("%s: classified %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTransportRefusalValid(t *testing.T) {
	t.Parallel()
	for _, r := range AllTransportRefusals {
		if !r.valid() {
			t.Errorf("registered refusal %q reports invalid", r)
		}
	}
	if TransportRefusal("").valid() {
		t.Error("zero refusal reports valid")
	}
}

func TestNetRunnerEnvironmentShutsOffSystemConfigAndPrompts(t *testing.T) {
	t.Parallel()
	want := []string{
		"GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=" + os.DevNull,
	}
	for name, invoke := range map[string]func(*netRunner) error{
		"unauthenticated": func(r *netRunner) error {
			_, _, err := r.run(t.Context(), nil, "ls-remote", "https://example.invalid/o/r.git")
			return err
		},
		"authenticated": func(r *netRunner) error {
			_, _, err := r.runAuthed(t.Context(), stubToken(), "ls-remote", "https://example.invalid/o/r.git")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := filepath.Join(t.TempDir(), "record")
			r, err := newNetRunner(stubGit(t, rec, "", 0), t.TempDir(), t.TempDir(), "https")
			if err != nil {
				t.Fatal(err)
			}
			if err := invoke(r); err != nil {
				t.Fatal(err)
			}
			envs := readStubRecord(t, rec).envs
			for _, entry := range want {
				if !slices.Contains(envs, entry) {
					t.Errorf("child environment lacks %q", entry)
				}
			}
		})
	}
}

func TestNewNetRunnerOpensOnlyHttpsAndFile(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"https", "file"} {
		if _, err := newNetRunner("git", t.TempDir(), t.TempDir(), scheme); err != nil {
			t.Errorf("newNetRunner(%q) = %v, want nil", scheme, err)
		}
	}
	for _, scheme := range []string{"", "http", "ssh", "git", "ext", "HTTPS"} {
		if _, err := newNetRunner("git", t.TempDir(), t.TempDir(), scheme); err == nil {
			t.Errorf("newNetRunner(%q) accepted a scheme the transport never opens", scheme)
		}
	}
}

func TestPinRepoRefusesSha256CheckoutAndKeepsTheIndexInScratch(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	r, err := newNetRunner("git", scratch, t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	sha1Checkout := filepath.Join(t.TempDir(), "sha1")
	gitOut(t, "", "init", "--object-format=sha1", sha1Checkout)
	if err := r.pinRepo(t.Context(), sha1Checkout); err != nil {
		t.Fatalf("pinRepo(sha1) = %v", err)
	}
	if want := "GIT_INDEX_FILE=" + filepath.Join(scratch, "index"); !slices.Contains(r.env, want) {
		t.Errorf("pinned environment lacks %q: %q", want, r.env)
	}

	r, err = newNetRunner("git", t.TempDir(), t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	sha256Checkout := filepath.Join(t.TempDir(), "sha256")
	gitOut(t, "", "init", "--object-format=sha256", sha256Checkout)
	if err := r.pinRepo(t.Context(), sha256Checkout); !errors.Is(err, ErrGitTransport) {
		t.Errorf("pinRepo(sha256) = %v, want %v", err, ErrGitTransport)
	}
}

func TestEveryNetRunnerPathCarriesTheHardenedPrefix(t *testing.T) {
	t.Parallel()
	want := transportConfig("https")
	for name, invoke := range map[string]func(*netRunner) error{
		"run": func(r *netRunner) error {
			_, _, err := r.run(t.Context(), nil, "rev-parse", "HEAD")
			return err
		},
		"runTo": func(r *netRunner) error {
			return r.runTo(t.Context(), io.Discard, "cat-file", "--batch")
		},
		"interact": func(r *netRunner) error {
			return r.interact(t.Context(), func(io.Writer, io.Reader) error { return nil }, "cat-file", "--batch")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := filepath.Join(t.TempDir(), "record")
			r, err := newNetRunner(stubGit(t, rec, "", 0), t.TempDir(), t.TempDir(), "https")
			if err != nil {
				t.Fatal(err)
			}
			if err := invoke(r); err != nil {
				t.Fatal(err)
			}
			args := readStubRecord(t, rec).args
			if len(args) < len(want) || !slices.Equal(args[:len(want)], want) {
				t.Errorf("argv = %q, want the hardened prefix %q", args, want)
			}
		})
	}
}

func TestRunAuthedFailsWhenTheHeaderFileCannotBeRemoved(t *testing.T) {
	t.Parallel()
	rec := filepath.Join(t.TempDir(), "record")
	r, err := newNetRunner(stubGit(t, rec, "rm -f \"$GIT_CONFIG_GLOBAL\"\nprintf 'refs\\n'\n", 0), t.TempDir(), t.TempDir(), "https")
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, err := r.runAuthed(t.Context(), stubToken(), "ls-remote", "https://example.invalid/o/r.git")
	if !errors.Is(err, ErrGitTransport) {
		t.Fatalf("runAuthed with an unremovable header file = %v, want %v", err, ErrGitTransport)
	}
	if stdout != nil {
		t.Errorf("failed invocation returned stdout %q", stdout)
	}
}

func TestRunToClassifiesFailuresFromStderrOnly(t *testing.T) {
	t.Parallel()
	rec := filepath.Join(t.TempDir(), "record")
	r, err := newNetRunner(stubGit(t, rec, "printf '!\\t0123:refs/heads/b\\t[rejected] (stale info)\\n'\n", 1), t.TempDir(), t.TempDir(), "https")
	if err != nil {
		t.Fatal(err)
	}
	err = r.runTo(t.Context(), io.Discard, "cat-file", "--batch")
	var tge *TransportGitError
	if !errors.As(err, &tge) {
		t.Fatalf("runTo = %v, want a *TransportGitError", err)
	}
	if tge.Refusal != RefusalUnknown {
		t.Errorf("runTo classified stdout content as %q, want %q", tge.Refusal, RefusalUnknown)
	}
}
