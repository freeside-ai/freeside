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
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestSnapshotWithoutDaemon(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "live.db")
	storetest.Copy(t, dbPath)
	st, err := store.Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "copy.db")
	var out bytes.Buffer
	if err := runSnapshotCommand(t.Context(), []string{"-db", dbPath, output}, &out, io.Discard); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != output {
		t.Fatalf("snapshot printed %q, want %q", got, output)
	}
	requireSnapshotReadable(t, output)
	requireSnapshotRefusesExisting(t, dbPath, output)
}

func requireSnapshotReadable(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("snapshot mode = %v, want 0600", mode)
	}
	copied, err := store.OpenReadOnly(t.Context(), path, store.Options{BusyTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	if err := copied.Close(); err != nil {
		t.Fatal(err)
	}
}

func requireSnapshotRefusesExisting(t *testing.T, dbPath, output string) {
	t.Helper()
	before, err := os.ReadFile(output) //nolint:gosec // test path is under t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	err = runSnapshotCommand(t.Context(), []string{"-db", dbPath, output}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "exists") {
		t.Fatalf("snapshot over an existing file: err = %v, want refusal", err)
	}
	after, err := os.ReadFile(output) //nolint:gosec // test path is under t.TempDir
	if err != nil {
		t.Fatalf("existing output removed: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("snapshot changed an existing output file")
	}
}

func TestSnapshotNeverCreatesTheSourceDatabase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "absent.db")
	err := runSnapshotCommand(t.Context(), []string{"-db", dbPath, filepath.Join(root, "copy.db")}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("snapshot of an absent database succeeded")
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot created the source database: %v", err)
	}
}

func TestSnapshotControlRefusesARelativeOutput(t *testing.T) {
	t.Parallel()
	const relative = "freeside-snapshot-relative.db"
	body, err := json.Marshal(snapshotRequest{Output: relative})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runSnapshotControl(t.Context(), openDeputyTestStore(t), body); err == nil ||
		!strings.Contains(err.Error(), "is not absolute") {
		t.Fatalf("control snapshot to %q = %v, want the relative-path refusal", relative, err)
	}
	if _, err := os.Stat(relative); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control snapshot wrote %s in the test's working directory: %v", relative, err)
	}
}

func TestWriteSnapshotRemovesTheFileItCreatedOnFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "live.db")
	storetest.Copy(t, dbPath)
	st, err := store.Open(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "copy.db")
	if err := writeSnapshot(t.Context(), st, output); err == nil {
		t.Fatal("snapshot from a closed store succeeded")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed snapshot left its output: %v", err)
	}
}
