package publish

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type treeScanFinding struct {
	description string
	path        string
}

func scanTreeForTokenForms(t *testing.T, root string) {
	t.Helper()
	findings, err := scanTreeForTokenFormsWithRead(root, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Errorf("%s in %s", finding.description, finding.path)
	}
}

func scanTreeForTokenFormsWithRead(root string, read func(string) ([]byte, error)) ([]treeScanFinding, error) {
	var findings []treeScanFinding
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if path != root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := read(path)
		if err != nil {
			if path != root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for _, form := range stubTokenForms() {
			if strings.Contains(string(data), form) {
				findings = append(findings, treeScanFinding{description: "token bytes on disk", path: path})
			}
		}
		if strings.Contains(strings.ToLower(string(data)), "extraheader") {
			findings = append(findings, treeScanFinding{description: "credential header config persisted", path: path})
		}
		return nil
	})
	return findings, err
}

func TestScanTreeForTokenFormsToleratesVanishingFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	vanishing := filepath.Join(root, "a-vanishing")
	surviving := filepath.Join(root, "b-surviving")
	if err := os.WriteFile(vanishing, []byte("temporary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(surviving, []byte(stubTokenValue), 0o600); err != nil {
		t.Fatal(err)
	}

	findings, err := scanTreeForTokenFormsWithRead(root, func(path string) ([]byte, error) {
		if path == vanishing {
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		}
		return os.ReadFile(path) //nolint:gosec // G304: test-owned fixture tree
	})
	if err != nil {
		t.Fatalf("scan with a vanishing file: %v", err)
	}
	if len(findings) != 1 || findings[0].path != surviving || findings[0].description != "token bytes on disk" {
		t.Fatalf("findings = %+v, want the token in the surviving file", findings)
	}
}

func TestScanTreeForTokenFormsToleratesVanishingDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	trigger := filepath.Join(root, "a-trigger")
	vanishing := filepath.Join(root, "b-vanishing")
	if err := os.WriteFile(trigger, []byte("trigger"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(vanishing, 0o700); err != nil {
		t.Fatal(err)
	}

	_, err := scanTreeForTokenFormsWithRead(root, func(path string) ([]byte, error) {
		if path == trigger {
			if err := os.Remove(vanishing); err != nil {
				return nil, err
			}
		}
		return os.ReadFile(path) //nolint:gosec // G304: test-owned fixture tree
	})
	if err != nil {
		t.Fatalf("scan with a vanishing directory: %v", err)
	}
}

func TestScanTreeForTokenFormsRejectsOtherReadErrors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	file := filepath.Join(root, "unreadable")
	if err := os.WriteFile(file, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := scanTreeForTokenFormsWithRead(root, func(path string) ([]byte, error) {
		return nil, &os.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
	})
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("scan error = %v, want permission error", err)
	}
}

func TestScanTreeForTokenFormsRejectsMissingRoot(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "missing")
	_, err := scanTreeForTokenFormsWithRead(root, os.ReadFile)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scan error = %v, want missing-root error", err)
	}
}

func TestTransportLeavesNoTokenOnDisk(t *testing.T) {
	t.Parallel()
	remote := newMirroredRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))); err != nil {
		t.Fatal(err)
	}
	scanTreeForTokenForms(t, co.Dir())
	scanTreeForTokenForms(t, remote.bare)
	scanTreeForTokenForms(t, remote.mirrorPath())
	scanTreeForTokenForms(t, remote.transport.credentialDir)
	if left, err := os.ReadDir(remote.transport.credentialDir); err != nil || len(left) != 0 {
		t.Errorf("credential directory after the push = %v, %v; want empty", left, err)
	}
}

func TestPinRepoRefusesForeignGitDir(t *testing.T) {
	t.Parallel()
	outer := t.TempDir()
	gitOut(t, "", "init", "--initial-branch=main", outer)
	inner := filepath.Join(outer, "nested", "checkout")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := newNetRunner("git", t.TempDir(), "", "file")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pinRepo(t.Context(), inner); err == nil {
		t.Fatal("pinRepo accepted a directory whose repository is a foreign ancestor")
	}
	for _, e := range r.env {
		if strings.HasPrefix(e, "GIT_DIR=") {
			t.Errorf("refused pin still recorded a git dir: %q", e)
		}
	}
}

func TestFetchBaseFailureDoesNotWedgeTheDir(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	dir := checkoutDir(t)
	if _, err := remote.transport.FetchBase(t.Context(), remote.repo, "absent", remote.baseSHA, dir); err == nil {
		t.Fatal("fetch of an absent branch succeeded")
	}
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, dir)
	if err != nil {
		t.Fatalf("retry after a failed materialization: %v", err)
	}
	if co.BaseSHA() != remote.baseSHA {
		t.Errorf("retry checkout = %+v", co)
	}
}

func TestPushRefusesRedirectingCheckoutConfig(t *testing.T) {
	t.Parallel()
	hostile := map[string]string{
		"url.file:///evil.insteadOf":         "file://",
		"http.https://evil.test.extraHeader": "X-Evil: 1",
		"credential.helper":                  "!echo evil",
		"remote.origin.url":                  "file:///evil",
		"include.path":                       "/tmp/evil-config",
		"core.sshCommand":                    "/bin/false",
	}
	for key, value := range hostile {
		t.Run(key, func(t *testing.T) {
			remote := newLocalRemote(t)
			counter := &countingTokenSource{}
			tr := &Transport{tokens: counter, gitPath: "git", remoteBase: remote.transport.remoteBase, scheme: "file", credentialDir: t.TempDir()}
			co, err := tr.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
			if err != nil {
				t.Fatal(err)
			}
			head := candidateHead(t, co)
			mints := counter.mints
			gitOut(t, co.Dir(), "config", "--local", key, value)
			if _, err := tr.PushHead(t.Context(), co, testGatedHead(t, tr, testIdentityInput(remote.repo, head))); err == nil {
				t.Fatalf("PushHead ran against a checkout carrying %s", key)
			}
			if counter.mints != mints {
				t.Errorf("refused push still minted a token (%d → %d)", mints, counter.mints)
			}
			refs := gitOut(t, remote.bare, "for-each-ref", "--format=%(refname)")
			if refs != "refs/heads/main" {
				t.Errorf("refused push had a remote effect: %s", refs)
			}
		})
	}
}

func TestAuthenticatedInvocationRechecksConfig(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	r, err := newNetRunner("git", t.TempDir(), "", "file")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pinRepo(t.Context(), co.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := r.assertPristineConfig(t.Context()); err != nil {
		t.Fatalf("freshly fetched checkout failed the gate: %v", err)
	}
	gitOut(t, co.Dir(), "config", "--local", "url.file:///evil.insteadOf", "file://")
	url := remote.transport.remoteBase + "/" + remote.repo + ".git"
	if _, _, err := r.runAuthed(t.Context(), stubToken(), "ls-remote", url, "refs/heads/main"); err == nil {
		t.Error("an authenticated invocation ran against a config modified after the call-site gate")
	}
	if _, _, err := r.run(t.Context(), nil, "rev-parse", "HEAD"); err != nil {
		t.Errorf("unauthenticated invocation should not be gated: %v", err)
	}
}

func TestPushRefusesCheckoutFromAnotherTransport(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	other := newLocalRemote(t)
	other.repo = remote.repo
	co, err := other.transport.FetchBase(t.Context(), other.repo, "main", other.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	if _, err := remote.transport.PushHead(t.Context(), co, testGatedHead(t, remote.transport, testIdentityInput(remote.repo, head))); err == nil {
		t.Error("PushHead accepted a checkout minted by a different transport instance")
	}
	if refs := gitOut(t, remote.bare, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main" {
		t.Errorf("refused push had a remote effect: %s", refs)
	}
}

func TestPushLeaseRefusesExistingRefAtProtocolLevel(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	co, err := remote.transport.FetchBase(t.Context(), remote.repo, "main", remote.baseSHA, checkoutDir(t))
	if err != nil {
		t.Fatal(err)
	}
	head := candidateHead(t, co)
	branch := "freeside/publish/raced"
	gitOut(t, remote.work, "push", remote.bare, remote.baseSHA+":refs/heads/"+branch)

	scratch := t.TempDir()
	r, err := newNetRunner("git", scratch, t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pinRepo(t.Context(), co.Dir()); err != nil {
		t.Fatal(err)
	}
	url := remote.transport.remoteBase + "/" + remote.repo + ".git"
	_, _, pushErr := r.runAuthed(t.Context(), stubToken(), pushArgs(url, head, branch)...)
	if pushErr == nil {
		t.Fatal("raced push succeeded; the create-only lease did not hold")
	}
	var tge *TransportGitError
	if !errors.As(pushErr, &tge) || tge.Refusal != RefusalStaleLease {
		t.Errorf("refusal = %v, want stale-lease", pushErr)
	}
	if got := gitOut(t, remote.bare, "rev-parse", "refs/heads/"+branch); got != remote.baseSHA {
		t.Errorf("remote ref moved to %s during a refused push", got)
	}
}
