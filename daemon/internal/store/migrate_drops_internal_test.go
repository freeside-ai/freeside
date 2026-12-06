package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/migrations"
)

func TestMigrationsDeclareDrops(t *testing.T) {
	t.Parallel()
	db := openRaw(t)
	if err := checkDeclaredDrops(context.Background(), db, migrations.FS); err != nil {
		t.Fatal(err)
	}
}

func TestDeclaredDropFixture(t *testing.T) {
	t.Parallel()
	const create = "CREATE TABLE t (id INTEGER PRIMARY KEY, b TEXT, g INTEGER GENERATED ALWAYS AS (id + 1) VIRTUAL) STRICT;"
	cases := []struct {
		name    string
		drop    string
		wantErr string
	}{
		{
			name:    "undeclared drop",
			drop:    "ALTER TABLE t DROP COLUMN b;",
			wantErr: "removes undeclared column t.b",
		},
		{
			name:    "undeclared generated column drop",
			drop:    "ALTER TABLE t DROP COLUMN g;",
			wantErr: "removes undeclared column t.g",
		},
		{
			name: "declared drop",
			drop: "-- drop: column t.b\nALTER TABLE t DROP COLUMN b;",
		},
		{
			name:    "declared drop still present",
			drop:    "-- drop: column t.b\nSELECT 1;",
			wantErr: "declares column t.b dropped but it was not removed",
		},
		{
			name: "table drop covers its columns",
			drop: "-- drop: table t\nDROP TABLE t;",
		},
		{
			name:    "malformed declaration",
			drop:    "-- drop: col t.b\nALTER TABLE t DROP COLUMN b;",
			wantErr: `unknown kind "col"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := mapFS(map[string]string{"0001_t.sql": create, "0002_drop.sql": tc.drop})
			err := checkDeclaredDrops(context.Background(), openRaw(t), fsys)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("checkDeclaredDrops: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("checkDeclaredDrops passed, want error containing %q", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("checkDeclaredDrops error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

type schemaName struct {
	kind string
	name string
}

func (n schemaName) String() string { return n.kind + " " + n.name }

var dropKinds = []string{"table", "column", "index", "trigger", "view"}

var dropDirective = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*drop[ \t]*:(.*)$`)

func declaredDrops(body string) ([]schemaName, error) {
	var drops []schemaName
	for _, m := range dropDirective.FindAllStringSubmatch(body, -1) {
		fields := strings.Fields(m[1])
		if len(fields) != 2 {
			return nil, fmt.Errorf("%q: want -- drop: <kind> <name>", strings.TrimSpace(m[0]))
		}
		n := schemaName{kind: fields[0], name: fields[1]}
		if !slices.Contains(dropKinds, n.kind) {
			return nil, fmt.Errorf("%q: unknown kind %q, want one of %s", strings.TrimSpace(m[0]), n.kind, strings.Join(dropKinds, ", "))
		}
		if isColumn := n.kind == "column"; isColumn != (strings.Count(n.name, ".") == 1) {
			return nil, fmt.Errorf("%q: a column is written table.column and no other name has a dot", strings.TrimSpace(m[0]))
		}
		drops = append(drops, n)
	}
	return drops, nil
}

func checkDeclaredDrops(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	history, err := loadMigrationHistory(fsys)
	if err != nil {
		return err
	}
	var problems []error
	if _, err := db.ExecContext(ctx, createSchemaMigrations); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	before, err := schemaNames(ctx, db)
	if err != nil {
		return err
	}
	for i, file := range history.files {
		body, err := fs.ReadFile(fsys, file)
		if err != nil {
			return fmt.Errorf("read migration %q: %w", file, err)
		}
		declared, err := declaredDrops(string(body))
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", file, err))
		}
		if err := applyMigration(ctx, db, fsys, history.baseline+i, file); err != nil {
			return err
		}
		after, err := schemaNames(ctx, db)
		if err != nil {
			return err
		}
		expected := make(map[schemaName]bool)
		for _, n := range declared {
			expected[n] = true
		}
		lost := make(map[schemaName]bool)
		for n := range before {
			if !after[n] {
				lost[n] = true
			}
		}
		for n := range lost {
			if !expected[n] && !columnOfLostRelation(n, lost) {
				problems = append(problems, fmt.Errorf("%s removes undeclared %s: add a -- drop: %s line", file, n, n))
			}
		}
		for n := range expected {
			if !lost[n] {
				problems = append(problems, fmt.Errorf("%s declares %s dropped but it was not removed", file, n))
			}
		}
		before = after
	}
	return errors.Join(problems...)
}

func columnOfLostRelation(n schemaName, lost map[schemaName]bool) bool {
	if n.kind != "column" {
		return false
	}
	relation, _, _ := strings.Cut(n.name, ".")
	return lost[schemaName{kind: "table", name: relation}] || lost[schemaName{kind: "view", name: relation}]
}

func schemaNames(ctx context.Context, db *sql.DB) (map[schemaName]bool, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT m.type, m.name, p.name
		FROM sqlite_schema AS m
		LEFT JOIN pragma_table_xinfo(m.name) AS p ON m.type IN ('table', 'view')
		WHERE m.type IN ('table', 'index', 'trigger', 'view')
		  AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'
		  AND m.name <> 'schema_migrations'`)
	if err != nil {
		return nil, fmt.Errorf("list schema names: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names := make(map[schemaName]bool)
	for rows.Next() {
		var (
			kind, name string
			column     sql.NullString
		)
		if err := rows.Scan(&kind, &name, &column); err != nil {
			return nil, fmt.Errorf("list schema names: %w", err)
		}
		names[schemaName{kind: kind, name: name}] = true
		if column.Valid {
			names[schemaName{kind: "column", name: name + "." + column.String}] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list schema names: %w", err)
	}
	return names, nil
}
