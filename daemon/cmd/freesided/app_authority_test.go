package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func openTestKeystore(t *testing.T, stateDir, credentialsDir string) (*publish.Keystore, error) {
	t.Helper()
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	return publish.NewKeystore(lock, credentialsDir)
}

func openTestAuthorityStore(t *testing.T, stateDir string) (*publish.InstallationAuthorityStore, error) {
	t.Helper()
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	return publish.NewInstallationAuthorityStore(lock)
}

func holdAppAuthority(t *testing.T, stateDir string) *publish.AuthorityWriterLock {
	t.Helper()
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	return lock
}

func TestSetupRefusesWhileAnotherHolderHasTheAppAuthority(t *testing.T) {
	t.Parallel()
	root := filepath.Join(resolvedTempDir(t), "freeside")
	layout, err := operations.Setup(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	holdAppAuthority(t, layout.StateDir)
	var stdout, stderr bytes.Buffer
	err = runSetupCommand(t.Context(),
		[]string{"-config-dir", root, "-operator", "example", "-operator-id", "42"},
		strings.NewReader(""), &stdout, &stderr, &http.Client{},
		"https://api.github.example", "https://github.example")
	if !errors.Is(err, publish.ErrAuthorityWriterLockHeld) || !strings.Contains(err.Error(), "freesided execution pause") {
		t.Fatalf("setup under a held lock = %v, want a refusal naming freesided execution pause", err)
	}
	if _, err := os.Stat(filepath.Join(layout.StateDir, "installation-authority.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("setup wrote the authority under a held lock: %v", err)
	}
}

func TestOnboardRefusesWhileAnotherHolderHasTheAppAuthority(t *testing.T) {
	t.Parallel()
	f := newOnboardIntentFixture(t)
	before, err := f.authority.Document(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stateDir := f.args[slices.Index(f.args, "-state-dir")+1]
	holdAppAuthority(t, stateDir)
	err = runOnboardCommand(t.Context(), f.args, io.Discard, io.Discard)
	if !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		t.Fatalf("onboard under a held lock = %v, want ErrAuthorityWriterLockHeld", err)
	}
	after, err := f.authority.Document(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("onboard changed the authority under a held lock:\n%+v\n%+v", before, after)
	}
}

func TestAcquireAppAuthorityNamesWhoLikelyHoldsIt(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	held, err := acquireAppAuthority(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	_, err = acquireAppAuthority(stateDir)
	if !errors.Is(err, publish.ErrAuthorityWriterLockHeld) ||
		!strings.Contains(err.Error(), "an executing prod or a deputy run") ||
		!strings.Contains(err.Error(), "freesided execution pause") {
		t.Fatalf("second acquire = %v, want the held lock naming prod and the deputy", err)
	}
}
