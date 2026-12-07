package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestStopRefusesWithoutDaemon(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	before := fileDigest(t, dbPath)
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
		t.Error("stop opened the store directly")
		return nil, errors.New("unexpected direct store open")
	}))
	_, err := runStopCommand(ctx, stopCommandConfig{DBPath: dbPath, TaskID: "task-1"})
	if err == nil || !strings.Contains(err.Error(), "no daemon is running") || !strings.Contains(err.Error(), "freesided abandon") {
		t.Fatalf("stop without daemon error = %v", err)
	}
	if after := fileDigest(t, dbPath); !bytes.Equal(before, after) {
		t.Fatal("stop without daemon changed the database")
	}
}

func TestParseStopRequiresFlags(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"no db":      {"-task", "task-1"},
		"no task":    {"-db", "state.db"},
		"positional": {"-db", "state.db", "-task", "task-1", "extra"},
	} {
		if _, err := parseStopCommand(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: parse accepted %v", name, args)
		}
	}
	cfg, err := parseStopCommand([]string{"-db", "state.db", "--task", "task-1"}, &bytes.Buffer{})
	if err != nil || cfg != (stopCommandConfig{DBPath: "state.db", TaskID: "task-1"}) {
		t.Fatalf("parse = %+v, %v", cfg, err)
	}
}

func fileDigest(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // G304: test-owned database path
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return sum[:]
}
