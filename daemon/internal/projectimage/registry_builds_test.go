package projectimage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNewRequiresAndResolvesDatabasePath(t *testing.T) {
	t.Parallel()
	record := func(context.Context, domain.ProjectImage) error { return nil }
	if _, err := New(Options{
		GitPath: "/bin/sh", ContainerPath: "/bin/sh", Record: record,
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("New with empty DatabasePath = %v, want ErrInvalidRequest", err)
	}
	dir := t.TempDir()
	if _, err := New(Options{
		GitPath: "/bin/sh", ContainerPath: "/bin/sh", DatabasePath: dir, Record: record,
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("New with directory DatabasePath = %v, want ErrInvalidRequest", err)
	}
	if _, err := New(Options{
		GitPath: "/bin/sh", ContainerPath: "/bin/sh",
		DatabasePath: filepath.Join(dir, "missing.db"), Record: record,
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("New with missing DatabasePath = %v, want ErrInvalidRequest", err)
	}

	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realDB := filepath.Join(realDir, "freeside.db")
	if err := os.WriteFile(realDB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(dir, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(realDB)
	if err != nil {
		t.Fatal(err)
	}
	builder, err := New(Options{
		GitPath: "/bin/sh", ContainerPath: "/bin/sh",
		DatabasePath: filepath.Join(linkDir, "freeside.db"), Record: record,
	})
	if err != nil {
		t.Fatalf("New with symlinked DatabasePath: %v", err)
	}
	if builder.databasePath != want {
		t.Fatalf("builder.databasePath = %q, want %q", builder.databasePath, want)
	}
}

func TestRegistryBuildRecordValidation(t *testing.T) {
	t.Parallel()
	lockDir := t.TempDir()
	const port = 5216
	validDB := filepath.Join(lockDir, "freeside.db")
	want := registryBuildRecord{
		Version:   registryBuildsVersion,
		Owner:     "owner-abc",
		Databases: []string{validDB},
	}
	if err := writeRegistryBuildRecord(lockDir, port, want); err != nil {
		t.Fatalf("writeRegistryBuildRecord: %v", err)
	}
	info, err := os.Stat(registryBuildRecordPath(lockDir, port))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode = %o, want 0600", info.Mode().Perm())
	}
	got, err := readRegistryBuildRecord(lockDir, port)
	if err != nil {
		t.Fatalf("readRegistryBuildRecord: %v", err)
	}
	if got.Version != want.Version || got.Owner != want.Owner || !slices.Equal(got.Databases, want.Databases) {
		t.Fatalf("read = %+v, want %+v", got, want)
	}

	for name, raw := range map[string]string{
		"unknown version": `{"version":2,"owner":"tok","databases":["/tmp/a.db"]}`,
		"empty owner":     `{"version":1,"owner":"","databases":["/tmp/a.db"]}`,
		"empty databases": `{"version":1,"owner":"tok","databases":[]}`,
		"relative path":   `{"version":1,"owner":"tok","databases":["relative/a.db"]}`,
		"unclean path":    `{"version":1,"owner":"tok","databases":["/tmp/../tmp/a.db"]}`,
		"duplicate key":   `{"version":1,"owner":"a","owner":"b","databases":["/tmp/a.db"]}`,
		"malformed json":  `{not-json`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(registryBuildRecordPath(dir, port), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readRegistryBuildRecord(dir, port); err == nil {
				t.Fatalf("readRegistryBuildRecord accepted %s", name)
			}
		})
	}
}

func TestRecordRegistryBuildLifecycle(t *testing.T) {
	t.Parallel()
	const port = 5216
	lockDir := t.TempDir()
	db1 := filepath.Join(lockDir, "db1.db")
	db2 := filepath.Join(lockDir, "db2.db")

	// Reuse build with no record writes nothing and succeeds.
	if err := recordRegistryBuild(lockDir, port, "legacy-owner", db1, false); err != nil {
		t.Fatalf("reuse without record: %v", err)
	}
	if _, err := os.Stat(registryBuildRecordPath(lockDir, port)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reuse without record created a record file (stat err = %v)", err)
	}

	// Starting build writes a fresh record.
	if err := recordRegistryBuild(lockDir, port, "owner-1", db1, true); err != nil {
		t.Fatalf("starting build: %v", err)
	}
	// Repeated build from db1 does not duplicate.
	if err := recordRegistryBuild(lockDir, port, "owner-1", db1, false); err != nil {
		t.Fatalf("repeated build: %v", err)
	}
	// Second database's reuse build appends once.
	if err := recordRegistryBuild(lockDir, port, "owner-1", db2, false); err != nil {
		t.Fatalf("second db reuse: %v", err)
	}
	rec, err := readRegistryBuildRecord(lockDir, port)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Owner != "owner-1" || !slices.Equal(rec.Databases, []string{db1, db2}) {
		t.Fatalf("record = %+v, want owner-1 with [%s %s]", rec, db1, db2)
	}

	// Reuse build on a registry whose owner differs from the record writes
	// nothing and leaves the record untouched.
	db3 := filepath.Join(lockDir, "db3.db")
	if err := recordRegistryBuild(lockDir, port, "other-owner", db3, false); err != nil {
		t.Fatalf("reuse with different owner: %v", err)
	}
	rec, err = readRegistryBuildRecord(lockDir, port)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Owner != "owner-1" || !slices.Equal(rec.Databases, []string{db1, db2}) {
		t.Fatalf("mismatched reuse mutated record to %+v", rec)
	}

	// Starting build replaces a stale record naming an earlier owner.
	if err := recordRegistryBuild(lockDir, port, "owner-2", db3, true); err != nil {
		t.Fatalf("replacement starting build: %v", err)
	}
	rec, err = readRegistryBuildRecord(lockDir, port)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Owner != "owner-2" || !slices.Equal(rec.Databases, []string{db3}) {
		t.Fatalf("replaced record = %+v, want owner-2 with [%s]", rec, db3)
	}

	// Reuse build with an undecodable record fails.
	if err := os.WriteFile(registryBuildRecordPath(lockDir, port), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordRegistryBuild(lockDir, port, "owner-2", db1, false); err == nil {
		t.Fatal("reuse build with corrupt record succeeded")
	}

	// Starting build fails when the record cannot be written. A regular file
	// as the lock directory fails the write for every user; a read-only
	// directory would not stop root, and the project-image room runs this
	// package's tests as root (#3835).
	notADirectory := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADirectory, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordRegistryBuild(notADirectory, port, "owner-3", db1, true); err == nil {
		t.Fatal("starting build with a regular file as the lock dir succeeded")
	}
}
