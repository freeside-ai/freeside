package store_test

import (
	"context"
	"io/fs"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func headVersion(t *testing.T) int {
	t.Helper()
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("no embedded migrations")
	}
	last := names[len(names)-1]
	version, err := strconv.Atoi(last[:4])
	if err != nil {
		t.Fatalf("migration %q has no version prefix: %v", last, err)
	}
	return version
}

func TestMigrateFreshAndIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	head := headVersion(t)
	path := filepath.Join(t.TempDir(), "store.db")

	s, err := store.Open(ctx, path, store.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	version, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if version != head {
		t.Fatalf("fresh database at version %d, want head %d", version, head)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = store.Open(ctx, path, store.Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	version, err = s.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion after reopen: %v", err)
	}
	if version != head {
		t.Fatalf("reopened database at version %d, want head %d", version, head)
	}
}
