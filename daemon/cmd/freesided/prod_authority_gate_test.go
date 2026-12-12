package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func TestProdServesDriverlessBesideADeputy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		lockHeld bool
		lease    bool
		wantCode string
	}{
		{name: "deputy holds the lock", lockHeld: true, wantCode: "app_authority_in_use"},
		{name: "a lease is present", lease: true, wantCode: "rig_lease_present"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			stateDir := filepath.Join(root, "app-state")
			if err := os.Mkdir(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			leaseRoot := t.TempDir()
			if tc.lease {
				_, leaseRoot, _ = acquireTestRig(t)
			}
			if tc.lockHeld {
				lock, err := publish.AcquireAuthorityWriterLock(stateDir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = lock.Close() })
			}
			dbPath := filepath.Join(root, "freeside.db")
			seedTemplateStore(t, dbPath)
			h, err := run(t.Context(), nil, config{
				Environment: environmentProd, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
				Claude:        &daemoncompose.ClaudeDriverConfig{StateRoot: stateDir},
				ProdAuthority: &daemoncompose.ProdAuthorityGate{LeaseRoot: leaseRoot},
			})
			if err != nil {
				t.Fatalf("prod beside a deputy did not start: %v", err)
			}
			t.Cleanup(func() {
				if err := h.Close(); err != nil {
					t.Error(err)
				}
			})
			if h.Workflow != nil {
				t.Fatal("prod composed a driver beside a deputy")
			}
			if !tc.lockHeld {
				lock, err := publish.AcquireAuthorityWriterLock(stateDir)
				if err != nil {
					t.Fatalf("driverless prod still holds the lock: %v", err)
				}
				_ = lock.Close()
			}
			items, err := h.Attention.ListAttentionItems(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var codes []string
			for _, snapshot := range items {
				if d := snapshot.Item.HealthDiagnostic; d != nil {
					codes = append(codes, d.Code)
				}
			}
			found := false
			for _, code := range codes {
				switch code {
				case tc.wantCode:
					found = true
				case "execution_not_configured", "app_authority_in_use", "rig_lease_present":
					t.Errorf("open card %s beside %s", code, tc.wantCode)
				}
			}
			if !found {
				t.Fatalf("cards %v lack %s", codes, tc.wantCode)
			}
			mode, running, err := newProductionRigHost().ProdExecution(t.Context(), dbPath)
			if err != nil || !running || mode != executionDisabled {
				t.Fatalf("probe = %q, running %t, %v; want disabled, running", mode, running, err)
			}
		})
	}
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
