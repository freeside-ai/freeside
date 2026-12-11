package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

func mapFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

func openRaw(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "store.db"), Options{})
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

func rawVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var version int
	err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	if err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	return version
}

func assertAtHead(t *testing.T, db *sql.DB) {
	t.Helper()
	want, err := CurrentSchemaVersion()
	if err != nil {
		t.Fatalf("current schema version: %v", err)
	}
	if got := rawVersion(t, db); got != want {
		t.Fatalf("schema version = %d, want %d", got, want)
	}
}

func TestCurrentSchemaVersion(t *testing.T) {
	t.Parallel()
	got, err := CurrentSchemaVersion()
	if err != nil {
		t.Fatalf("current schema version: %v", err)
	}
	dir := filepath.Join("..", "..", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read migrations directory: %v", err)
	}
	var onDisk, sqlFiles []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") {
			onDisk = append(onDisk, entry.Name())
		}
		if strings.HasSuffix(entry.Name(), ".sql") {
			sqlFiles = append(sqlFiles, entry.Name())
		}
	}
	if len(sqlFiles) == 0 {
		t.Fatalf("no migration files in %s", dir)
	}
	var stray []string
	for _, name := range onDisk {
		if _, err := fs.Stat(migrations.FS, name); err != nil {
			stray = append(stray, name)
		}
	}
	if len(stray) > 0 {
		t.Fatalf("files in %s not embedded: %v", dir, stray)
	}
	last, err := migrationVersion(sqlFiles[len(sqlFiles)-1])
	if err != nil {
		t.Fatal(err)
	}
	if got != last {
		t.Fatalf("current schema version = %d, want %d, the version of %s", got, last, sqlFiles[len(sqlFiles)-1])
	}
}

func TestFailingMigrationRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRaw(t)
	fsys := mapFS(map[string]string{
		"0001_ok.sql":  "CREATE TABLE ok (id INTEGER PRIMARY KEY) STRICT;",
		"0002_bad.sql": "CREATE TABLE partial (id INTEGER PRIMARY KEY) STRICT;\nCREATE TABLE oops (;",
	})

	if err := migrate(ctx, db, fsys); err == nil {
		t.Fatal("migrate succeeded, want failure from 0002_bad.sql")
	}
	if got := rawVersion(t, db); got != 1 {
		t.Fatalf("schema version after failed migration = %d, want 1", got)
	}
	assertTableExists(t, db, "ok", true)
	assertTableExists(t, db, "partial", false)
}

func assertTableExists(t *testing.T, db *sql.DB, name string, want bool) {
	t.Helper()
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, name).Scan(&n)
	if err != nil {
		t.Fatalf("query sqlite_schema: %v", err)
	}
	if got := n == 1; got != want {
		t.Fatalf("table %q exists = %v, want %v", name, got, want)
	}
}

func TestMigrationFileValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		files map[string]string
	}{
		{"gap", map[string]string{
			"0001_a.sql": "SELECT 1;",
			"0003_c.sql": "SELECT 1;",
		}},
		{"duplicate version", map[string]string{
			"0001_a.sql": "SELECT 1;",
			"0001_b.sql": "SELECT 1;",
		}},
		{"bad name", map[string]string{
			"first.sql": "SELECT 1;",
		}},
		{"not starting at 0001, with no squashed history", map[string]string{
			"0002_a.sql": "SELECT 1;",
		}},
		{"squashed history short of the baseline", map[string]string{
			"0003_base.sql": "SELECT 1;",
			squashedHistoryFile: "1 0001_a.sql " + contentaddr.Sum([]byte("a")) + "\n" +
				"2 0002_b.sql " + contentaddr.Sum([]byte("b")) + "\n",
		}},
		{"squashed history out of order", map[string]string{
			"0002_base.sql": "SELECT 1;",
			squashedHistoryFile: "2 0002_b.sql " + contentaddr.Sum([]byte("b")) + "\n" +
				"1 0001_a.sql " + contentaddr.Sum([]byte("a")) + "\n",
		}},
		{"squashed history names a file of another version", map[string]string{
			"0002_base.sql": "SELECT 1;",
			squashedHistoryFile: "1 0001_a.sql " + contentaddr.Sum([]byte("a")) + "\n" +
				"2 0003_b.sql " + contentaddr.Sum([]byte("b")) + "\n",
		}},
		{"squashed history digest not canonical", map[string]string{
			"0002_base.sql": "SELECT 1;",
			squashedHistoryFile: "1 0001_a.sql " + contentaddr.Sum([]byte("a")) + "\n" +
				"2 0002_b.sql sha256:short\n",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadMigrationHistory(mapFS(tc.files)); err == nil {
				t.Fatal("loadMigrationHistory succeeded, want error")
			}
		})
	}
}

func TestMigrateRejectsDivergedHistory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		diverged map[string]string
	}{
		{"renamed file", map[string]string{
			"0001_rewritten.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY) STRICT;",
		}},
		{"rewritten content under the same name", map[string]string{
			"0001_original.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY, extra TEXT) STRICT;",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := openRaw(t)
			if err := migrate(ctx, db, mapFS(map[string]string{
				"0001_original.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY) STRICT;",
			})); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if err := migrate(ctx, db, mapFS(tc.diverged)); err == nil {
				t.Fatal("migrate accepted a diverged history, want error")
			}
		})
	}
}

func TestPragmasOnEveryConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := openDB(path, Options{})
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()
	db.SetMaxOpenConns(2)

	first, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("first conn: %v", err)
	}
	defer func() { _ = first.Close() }()
	second, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("second conn: %v", err)
	}
	defer func() { _ = second.Close() }()

	for i, conn := range []*sql.Conn{first, second} {
		p, err := connPragmas(ctx, conn)
		if err != nil {
			t.Fatalf("writable conn %d pragmas: %v", i+1, err)
		}
		if !p.ForeignKeys || p.Synchronous != 2 || p.JournalMode != "wal" ||
			p.CacheSize != -65536 || p.TempStore != 2 ||
			p.BusyTimeout != DefaultBusyTimeout || p.LockingMode != "normal" {
			t.Fatalf("writable conn %d pragmas = %+v, want wal/FULL/foreign keys on/cache_size=-65536/temp_store=2/busy_timeout=%v/locking_mode=normal",
				i+1, p, DefaultBusyTimeout)
		}
	}

	roDB, err := openReadOnlyDB(path, Options{})
	if err != nil {
		t.Fatalf("openReadOnlyDB: %v", err)
	}
	defer func() {
		if err := roDB.Close(); err != nil {
			t.Errorf("close read-only: %v", err)
		}
	}()
	roDB.SetMaxOpenConns(2)

	roFirst, err := roDB.Conn(ctx)
	if err != nil {
		t.Fatalf("read-only first conn: %v", err)
	}
	defer func() { _ = roFirst.Close() }()
	roSecond, err := roDB.Conn(ctx)
	if err != nil {
		t.Fatalf("read-only second conn: %v", err)
	}
	defer func() { _ = roSecond.Close() }()

	for i, conn := range []*sql.Conn{roFirst, roSecond} {
		p, err := connPragmas(ctx, conn)
		if err != nil {
			t.Fatalf("read-only conn %d pragmas: %v", i+1, err)
		}
		if !p.ForeignKeys || p.CacheSize != -65536 || p.TempStore != 2 ||
			p.BusyTimeout != DefaultBusyTimeout || p.LockingMode != "normal" {
			t.Fatalf("read-only conn %d pragmas = %+v, want foreign keys on/cache_size=-65536/temp_store=2/busy_timeout=%v/locking_mode=normal",
				i+1, p, DefaultBusyTimeout)
		}
	}
}

func TestMigrationErrorNamesTheFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := openDB(filepath.Join(t.TempDir(), "store.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	fsys := fstest.MapFS{
		"0001_good.sql": {Data: []byte(`CREATE TABLE good (id INTEGER PRIMARY KEY) STRICT;`)},
		"0002_bad.sql":  {Data: []byte(`CREATE TABLE good (id INTEGER PRIMARY KEY) STRICT;`)},
	}
	err = migrate(ctx, db, fsys)
	var migration *MigrationError
	if !errors.As(err, &migration) || migration.Name != "0002_bad.sql" {
		t.Fatalf("migrate: err = %v, want a MigrationError naming 0002_bad.sql", err)
	}
	if !strings.HasPrefix(err.Error(), `migration "0002_bad.sql": `) {
		t.Fatalf("err text = %q, want the established migration prefix", err.Error())
	}
}

func TestMigrateRefusesARecordedHistoryWithAGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openRaw(t)
	fsys := mapFS(map[string]string{
		"0001_a.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY) STRICT;",
		"0002_b.sql": "CREATE TABLE b (id INTEGER PRIMARY KEY) STRICT;",
		"0003_c.sql": "CREATE TABLE c (id INTEGER PRIMARY KEY) STRICT;",
	})
	if err := migrate(ctx, db, fsys); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, fsys); err == nil || !strings.Contains(err.Error(), "not contiguous") {
		t.Fatalf("migrate: err = %v, want a history with a gap refused", err)
	}
}
