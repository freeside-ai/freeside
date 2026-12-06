package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
)

var runIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestRunMintsADistinctRunIDPerStart(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	start := func() string {
		t.Helper()
		h, err := run(t.Context(), nil, config{Environment: environmentProd, DBPath: dbPath, ListenAddr: "127.0.0.1:0"})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		ready := h.Readiness()
		if err := h.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if ready.Environment != string(environmentProd) || !runIDPattern.MatchString(ready.RunID) {
			t.Fatalf("readiness = %+v, want prod with a 32-hex run_id", ready)
		}
		return ready.RunID
	}
	if first, second := start(), start(); first == second {
		t.Fatalf("two starts published the same run_id %q", first)
	}
}

func TestReadinessFileIsPrivateMintedAfterStartupAndUsable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	clockNow := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	seedTemplateStore(t, filepath.Join(root, "freeside.db"))
	h, err := run(ctx, nil, config{
		Environment:       environmentDev,
		DBPath:            filepath.Join(root, "freeside.db"),
		FakeDriverDir:     filepath.Join(root, "driver"),
		StateDir:          stateDir,
		ListenAddr:        "127.0.0.1:0",
		ReconcileInterval: 10 * time.Millisecond,
		seams: daemoncompose.StartSeams{
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return clockNow
			},
			AfterBackgroundStart: func() error {
				clockMu.Lock()
				clockNow = clockNow.Add(11 * time.Minute)
				clockMu.Unlock()
				return nil
			},
		},
	})
	if err != nil {
		cancel()
		t.Fatalf("run: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := h.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	path := filepath.Join(stateDir, daemonshell.ReadinessFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat readiness file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("readiness mode = %04o, want 0600", got)
	}
	body, err := os.ReadFile(path) //nolint:gosec // test-owned temporary path
	if err != nil {
		t.Fatalf("read readiness: %v", err)
	}
	var ready daemonshell.Readiness
	if err := json.Unmarshal(body, &ready); err != nil {
		t.Fatalf("decode readiness: %v", err)
	}
	if ready != h.Readiness() || ready.APIURL == "" || ready.PairingCode == "" {
		t.Fatalf("readiness = %+v, want %+v", ready, h.Readiness())
	}
	if ready.Environment != string(environmentDev) {
		t.Fatalf("readiness environment = %q, want %q", ready.Environment, environmentDev)
	}
	if !runIDPattern.MatchString(ready.RunID) {
		t.Fatalf("readiness run_id = %q, want 32 lowercase hex characters", ready.RunID)
	}
	response, err := http.Get(ready.APIURL + "/health")
	if err != nil {
		t.Fatalf("GET readiness api_url health: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", response.StatusCode)
	}
	pairingBody, err := json.Marshal(map[string]string{
		"pairing_code": ready.PairingCode,
		"display_name": "Readiness file fixture",
	})
	if err != nil {
		t.Fatalf("encode pairing request: %v", err)
	}
	pairingResponse, err := http.Post(ready.APIURL+"/pairing", "application/json", bytes.NewReader(pairingBody))
	if err != nil {
		t.Fatalf("pair through readiness api_url: %v", err)
	}
	defer func() { _ = pairingResponse.Body.Close() }()
	if pairingResponse.StatusCode != http.StatusCreated {
		t.Fatalf("pair through readiness file = %d, want 201", pairingResponse.StatusCode)
	}
}
