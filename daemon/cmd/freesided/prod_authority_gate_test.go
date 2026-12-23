package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestProdServesDriverlessBesideADeputy(t *testing.T) {
	t.Parallel()
	p := newPausableProd(t)
	holdAppAuthority(t, p.stateDir)
	h := p.start(t)
	defer closeDaemon(t, h)
	requireOnlyDriverlessCard(t, h, "app_authority_in_use", false)
	mode, running, err := probeProdExecution(t.Context(), p.dbPath)
	if err != nil || !running || mode != executionDisabled {
		t.Fatalf("probe = %q, running %t, %v; want disabled, running", mode, running, err)
	}
}

func leaveRigLeaseFile(t *testing.T, home string) {
	t.Helper()
	leaseRoot := filepath.Join(home, ".freeside", "rig-locks")
	if err := os.MkdirAll(leaseRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leaseRoot, "production-rig.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLeftoverRigLeaseFileStopsNeitherProdNorResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	leaveRigLeaseFile(t, home)
	f := newStoredProdFixture(t)
	f.importRunSettings(t)
	f.set(t, "", "execution", `{"enabled":true}`)
	f.set(t, "project-widgets", "enabled", `{"enabled":true}`)

	const pastTheAuthorityGate = "host_check_failed"
	h := f.start(t)
	executionCard(t, h, pastTheAuthorityGate)
	execution(t, f.dbPath, executionPauseRequest)
	requireRestartRequested(t, h)
	closeDaemon(t, h)

	h = f.start(t)
	executionCard(t, h, "execution_paused")
	if _, stderr := execution(t, f.dbPath, executionPauseResume); stderr != "" {
		t.Fatalf("resume beside a leftover lease file wrote %q", stderr)
	}
	requireRestartRequested(t, h)
	closeDaemon(t, h)

	h = f.start(t)
	executionCard(t, h, pastTheAuthorityGate)
}

func TestDeputyRefusesBesideAnExecutingProd(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	appState, _ := prodAppDirs(t, home)
	deputyRoot := filepath.Join(base, "deputy")
	if err := os.MkdirAll(filepath.Join(deputyRoot, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	prodDaemon := fakeProdDaemon(t, `echo '{"installation_authority":{"writes":1,"accepts":[1]},"installation_janitor_journal":{"writes":1,"accepts":[1]}}'`)
	prod, err := publish.AcquireAuthorityWriterLock(appState)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prod.Close() }()
	host := deputyHost{
		now:            deputyTestNow,
		accountHome:    func() (string, error) { return home, nil },
		physicalMemory: func() (uint64, error) { return 32 << 30, nil },
		prodExecution:  func(context.Context, string) (executionMode, bool, error) { return executionDisabled, false, nil },
	}
	var stdout, stderr bytes.Buffer
	err = runDeputy(t.Context(), func() {}, []string{
		"-root", deputyRoot, "-listen", "127.0.0.1:0", "-prod-daemon", prodDaemon,
	}, &stdout, &stderr, host)
	if !errors.Is(err, publish.ErrAuthorityWriterLockHeld) || !strings.Contains(err.Error(), "freesided execution pause") {
		t.Fatalf("deputy beside an executing prod: %v, want a held-lock refusal naming execution pause", err)
	}
	if _, err := os.Stat(filepath.Join(deputyRoot, "daemon", "rig-acquisition.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused deputy wrote rig-acquisition.json: %v", err)
	}
}
