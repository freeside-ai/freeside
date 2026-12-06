package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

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

func TestSnapshotRejectsBadArguments(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cases := map[string][]string{
		"missing db":     {filepath.Join(root, "copy.db")},
		"missing output": {"-db", filepath.Join(root, "live.db")},
		"extra output":   {"-db", filepath.Join(root, "live.db"), filepath.Join(root, "a.db"), filepath.Join(root, "b.db")},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := runSnapshotCommand(t.Context(), args, io.Discard, io.Discard); err == nil {
				t.Fatalf("snapshot %v succeeded, want error", args)
			}
		})
	}
}

func TestSnapshotThroughExclusiveDaemon(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "live.db")
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{Environment: environmentDev, DBPath: dbPath, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})

	var doctorOut bytes.Buffer
	err = runDoctorCommand(t.Context(), []string{
		"-db", dbPath, "-backend-configuration-digest", "sha256:" + strings.Repeat("a", 64),
	}, &doctorOut, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unhealthy") || !json.Valid(doctorOut.Bytes()) {
		t.Fatalf("routed doctor = %s, %v", doctorOut.String(), err)
	}

	output := filepath.Join(root, "copy.db")
	var out bytes.Buffer
	if err := runSnapshotCommand(t.Context(), []string{"-db", dbPath, output}, &out, io.Discard); err != nil {
		t.Fatalf("routed snapshot: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != output {
		t.Fatalf("snapshot printed %q, want %q", got, output)
	}
	requireSnapshotReadable(t, output)
	requireSnapshotRefusesExisting(t, dbPath, output)

	live, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(50)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Close() }()
	var tables int
	err = live.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master`).Scan(&tables)
	var driverErr *sqlite.Error
	if !errors.As(err, &driverErr) || driverErr.Code()&0xff != sqlite3.SQLITE_BUSY {
		t.Fatalf("second handle on the live file: err = %v, want SQLITE_BUSY", err)
	}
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
