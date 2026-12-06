package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// executionHostTestKey is an ed25519 public key ssh-keygen made.
const executionHostTestKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEEVEtRYIIStrP3D7aYA1z1p6xPGw+NBygKE7eBDO+Ow"

// fakeExecutionHostKeyscan points add at a keyscan that answers with key.
// It replaces a package variable, so a test that calls it isn't parallel.
func fakeExecutionHostKeyscan(t *testing.T, key string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh-keyscan")
	execfixture.Write(t, path, []byte("#!/bin/sh\necho '# host:22 SSH-2.0-OpenSSH'\necho \"host "+key+"\"\n"), 0o755)
	previous := executionHostKeyscan
	executionHostKeyscan = path
	t.Cleanup(func() { executionHostKeyscan = previous })
}

func runExecutionHost(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runExecutionHostCommand(t.Context(), args, &stdout, io.Discard)
	return stdout.String(), err
}

func addExecutionHost(t *testing.T, dbPath, name string, extra ...string) (executionHostAddResult, error) {
	t.Helper()
	args := append([]string{"add", "-db", dbPath, "-name", name, "-address", "mini.example:2222", "-account", "agent"}, extra...)
	out, err := runExecutionHost(t, args...)
	var result executionHostAddResult
	if err == nil {
		if decodeErr := json.Unmarshal([]byte(out), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", out, decodeErr)
		}
	}
	return result, err
}

func listExecutionHosts(t *testing.T, dbPath string) []domain.ExecutionHost {
	t.Helper()
	out, err := runExecutionHost(t, "list", "-db", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []domain.ExecutionHost
	if err := json.Unmarshal([]byte(out), &hosts); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return hosts
}

// TestExecutionHostAddPinsTheScannedKey: add records the scanned key under
// a fresh id, starting unreachable, and refuses a duplicate name and a
// fingerprint that isn't the scanned key's, recording nothing for either.
// A host removed and named again gets another id, so it has none of the
// old one's conformance records.
//
//nolint:paralleltest // Serial: replaces the package's executionHostKeyscan.
func TestExecutionHostAddPinsTheScannedKey(t *testing.T) {
	fakeExecutionHostKeyscan(t, executionHostTestKey)
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	if err := storetest.Open(t, dbPath, store.Options{}).Close(); err != nil {
		t.Fatal(err)
	}
	fingerprint, err := cordonhost.Fingerprint(executionHostTestKey)
	if err != nil {
		t.Fatal(err)
	}

	added, err := addExecutionHost(t, dbPath, "mini", "-host-key-fingerprint", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	host := added.Host
	if host.ID == "" || host.ID == domain.DaemonHostID || host.Name != "mini" || added.HostKeyFingerprint != fingerprint ||
		host.Reach == nil || *host.Reach != (domain.HostReach{Address: "mini.example:2222", HostKey: executionHostTestKey}) ||
		host.RunAccount.Name == nil || *host.RunAccount.Name != "agent" || host.RunAccount.DaemonOwner ||
		len(host.Conditions) != 1 || host.Conditions[0].Condition != domain.ExecutionHostUnreachable {
		t.Fatalf("added = %+v", added)
	}
	hosts := listExecutionHosts(t, dbPath)
	if len(hosts) != 2 || hosts[0].ID != domain.DaemonHostID && hosts[1].ID != domain.DaemonHostID {
		t.Fatalf("hosts = %+v; want the daemon's and mini", hosts)
	}

	if _, err := addExecutionHost(t, dbPath, "mini"); !errors.Is(err, domain.ErrExecutionHostExists) {
		t.Fatalf("a second host named mini = %v; want ErrExecutionHostExists", err)
	}
	if _, err := addExecutionHost(t, dbPath, "studio", "-host-key-fingerprint", "SHA256:other"); err == nil ||
		!strings.Contains(err.Error(), fingerprint) {
		t.Fatalf("a fingerprint mismatch = %v; want a refusal naming the scanned fingerprint", err)
	}
	if hosts := listExecutionHosts(t, dbPath); len(hosts) != 2 {
		t.Fatalf("hosts after the refusals = %+v; want only the daemon's and mini", hosts)
	}

	if out, err := runExecutionHost(t, "remove", "-db", dbPath, "-name", "mini"); err != nil || !strings.Contains(out, string(host.ID)) {
		t.Fatalf("remove = %q, %v", out, err)
	}
	if _, err := runExecutionHost(t, "remove", "-db", dbPath, "-name", "mini"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("removing a removed host = %v; want ErrNotFound", err)
	}
	again, err := addExecutionHost(t, dbPath, "mini")
	if err != nil {
		t.Fatal(err)
	}
	if again.Host.ID == host.ID {
		t.Fatalf("mini named again kept its old id %q", host.ID)
	}
	st := storetest.Open(t, dbPath, store.Options{})
	defer func() { _ = st.Close() }()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, found, err := tx.LatestBackendConformance(t.Context(), again.Host.ID, domain.BackendCordonedHostProcess)
		if err == nil && found {
			t.Error("mini named again has a conformance record")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestExecutionHostPublicKeyPrintsTheDaemonKey: public-key makes the key
// where the composition's forward reads it and prints the same public half
// on every call.
func TestExecutionHostPublicKeyPrintsTheDaemonKey(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(cordonhost.SSHKeygen); err != nil {
		t.Skipf("no %s: %v", cordonhost.SSHKeygen, err)
	}
	stateDir := t.TempDir()
	first, err := runExecutionHost(t, "public-key", "-state-dir", stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cordonhost.CheckHostKey(strings.TrimSpace(first)); err != nil {
		t.Fatalf("public-key printed %q: %v", first, err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "execution-hosts", "ssh", cordonhost.DaemonKeyName)); err != nil {
		t.Fatalf("the daemon's key: %v", err)
	}
	second, err := runExecutionHost(t, "public-key", "-state-dir", stateDir)
	if err != nil || second != first {
		t.Fatalf("a second public-key = %q, %v; want %q", second, err, first)
	}
}

func TestNewExecutionHostIDIsAFreshHostKeyAlias(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seen := map[domain.ExecutionHostID]bool{}
	for range 2 {
		id, err := newExecutionHostID()
		if err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("newExecutionHostID repeated %q", id)
		}
		seen[id] = true
		if err := cordonhost.WriteKnownHosts(filepath.Join(dir, string(id)), string(id), executionHostTestKey); err != nil {
			t.Fatalf("the id %q is no host key alias: %v", id, err)
		}
	}
}
