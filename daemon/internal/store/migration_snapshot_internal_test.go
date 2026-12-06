package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/migrations"
)

var snapshots = struct {
	sync.Mutex
	images map[int][]byte
}{images: map[int][]byte{}}

const snapshotStride = 16

func migrateImage(ctx context.Context, base []byte, version int) ([]byte, error) {
	prefix, err := migrationsThrough(version)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "freeside-store-snapshot-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "store.db")
	if base != nil {
		if err := os.WriteFile(path, base, 0o600); err != nil {
			return nil, err
		}
	}
	db, err := openDB(path, Options{})
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, db, prefix); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path) //nolint:gosec // test-owned scratch path
}

func snapshotImage(version int) ([]byte, error) {
	snapshots.Lock()
	defer snapshots.Unlock()
	if image, ok := snapshots.images[version]; ok {
		return image, nil
	}
	history, err := loadMigrationHistory(migrations.FS)
	if err != nil {
		return nil, err
	}
	from := 0
	var image []byte
	for v := version - 1; v >= history.baseline; v-- {
		if cached, ok := snapshots.images[v]; ok {
			from, image = v, cached
			break
		}
	}
	if image == nil && version >= history.baseline {
		next, err := migrateImage(context.Background(), nil, history.baseline)
		if err != nil {
			return nil, err
		}
		from = history.baseline
		snapshots.images[from], image = next, next
	}
	for stop := (from/snapshotStride + 1) * snapshotStride; stop <= version; stop += snapshotStride {
		next, err := migrateImage(context.Background(), image, stop)
		if err != nil {
			return nil, err
		}
		snapshots.images[stop], image = next, next
	}
	if _, ok := snapshots.images[version]; !ok {
		next, err := migrateImage(context.Background(), image, version)
		if err != nil {
			return nil, err
		}
		snapshots.images[version], image = next, next
	}
	return image, nil
}

func versionBefore(t testing.TB, before string) int {
	t.Helper()
	history, err := loadMigrationHistory(migrations.FS)
	if err != nil {
		t.Fatalf("list migrations: %v", err)
	}
	count, _ := slices.BinarySearch(history.files, before)
	if count < 1 {
		t.Fatalf("no migration sorts before %q", before)
	}
	return history.baseline + count - 1
}

func copySnapshotThrough(t testing.TB, path, before string) {
	t.Helper()
	copySnapshotAt(t, path, versionBefore(t, before))
}

func copySnapshotAt(t testing.TB, path string, version int) {
	t.Helper()
	image, err := snapshotImage(version)
	if err != nil {
		t.Fatalf("build snapshot at version %d: %v", version, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("create snapshot copy: %v", err)
	}
	if _, err := f.Write(image); err != nil {
		_ = f.Close()
		t.Fatalf("copy snapshot: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close snapshot copy: %v", err)
	}
}

func openRawThrough(t *testing.T, before string) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	copySnapshotThrough(t, path, before)
	db, err := openDB(path, Options{})
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if got, want := rawVersion(t, db), versionBefore(t, before); got != want {
		t.Fatalf("snapshot before %s at schema version %d, want %d", before, got, want)
	}
	return db
}

func TestMigrationSnapshotsMatchInProcessMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	history, err := loadMigrationHistory(migrations.FS)
	if err != nil {
		t.Fatalf("list migrations: %v", err)
	}
	stepped := openRaw(t)
	var image []byte
	for version := history.baseline; version <= history.head(); version++ {
		prefix, err := migrationsThrough(version)
		if err != nil {
			t.Fatal(err)
		}
		if err := migrate(ctx, stepped, prefix); err != nil {
			t.Fatalf("step to version %d: %v", version, err)
		}
		image, err = migrateImage(ctx, image, version)
		if err != nil {
			t.Fatalf("snapshot version %d: %v", version, err)
		}
		snapshot := openRawImage(t, image)
		if got, want := schemaShape(t, snapshot), schemaShape(t, stepped); !slices.Equal(got, want) {
			t.Fatalf("version %d: snapshot schema differs from in-process migration\nsnapshot: %q\nstepped:  %q", version, got, want)
		}
		if err := snapshot.Close(); err != nil {
			t.Fatalf("close snapshot: %v", err)
		}
	}
}

func openRawImage(t *testing.T, image []byte) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(path, image, 0o600); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	db, err := openDB(path, Options{})
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	return db
}

func schemaShape(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var shape []string
	for _, query := range []string{
		`SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`,
		`SELECT CAST(version AS TEXT), name, digest, '' FROM schema_migrations ORDER BY version`,
	} {
		rows, err := db.Query(query)
		if err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		for rows.Next() {
			var a, b, c, d string
			if err := rows.Scan(&a, &b, &c, &d); err != nil {
				_ = rows.Close()
				t.Fatalf("scan: %v", err)
			}
			shape = append(shape, fmt.Sprintf("%s|%s|%s|%s", a, b, c, d))
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows: %v", err)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close rows: %v", err)
		}
	}
	return shape
}
