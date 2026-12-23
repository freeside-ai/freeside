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

type copiedColumn struct{ table, column, value string }

func copyRowsThrough(t *testing.T, st *Store, before string, extra ...copiedColumn) {
	t.Helper()
	ctx := t.Context()
	seeded := st.db
	var seededPath string
	if err := seeded.QueryRowContext(ctx,
		`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&seededPath); err != nil {
		t.Fatalf("find the seeded store's file: %v", err)
	}
	older := openRawThrough(t, before)
	conn, err := older.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`ATTACH DATABASE ? AS head`, seededPath)
	exec(`PRAGMA foreign_keys = OFF`)
	for _, table := range sharedTables(t, conn) {
		columns, values := table.columns, table.columns
		for _, add := range extra {
			if add.table == table.name {
				columns += ", " + add.column
				values += ", " + add.value
			}
		}
		exec(`INSERT OR REPLACE INTO main."` + table.name + `" (` + columns + `) SELECT ` + values +
			` FROM head."` + table.name + `"`)
	}
	exec(`PRAGMA foreign_keys = ON`)
	exec(`DETACH DATABASE head`)
	var violations int
	if err := conn.QueryRowContext(ctx,
		`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil {
		t.Fatal(err)
	}
	if violations != 0 {
		t.Fatalf("rows copied to the schema before %s break %d foreign keys", before, violations)
	}
	st.db = older
	t.Cleanup(func() { st.db = seeded })
}

type sharedTable struct{ name, columns string }

func sharedTables(t *testing.T, conn *sql.Conn) []sharedTable {
	t.Helper()
	const runsTriggerNeedsTasksFirst = `older.name <> 'tasks'`
	rows, err := conn.QueryContext(t.Context(), `
		SELECT older.name, group_concat('"' || col.name || '"', ', ')
		FROM main.sqlite_schema AS older
		JOIN head.sqlite_schema AS newer ON newer.type = 'table' AND newer.name = older.name
		JOIN pragma_table_info(older.name, 'main') AS col
		JOIN pragma_table_info(older.name, 'head') AS kept ON kept.name = col.name
		WHERE older.type = 'table' AND older.name <> 'schema_migrations' AND older.name NOT LIKE 'sqlite_%'
		GROUP BY older.name
		ORDER BY `+runsTriggerNeedsTasksFirst+`, older.name`)
	if err != nil {
		t.Fatalf("list shared tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var tables []sharedTable
	for rows.Next() {
		var table sharedTable
		if err := rows.Scan(&table.name, &table.columns); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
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
