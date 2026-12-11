package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashClosureTracksOnlyImportedPackages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		editFile    string
		newContent  string
		wantChanged bool
	}{
		{
			name:        "edit outside closure keeps hash",
			editFile:    filepath.Join("outside", "outside.go"),
			newContent:  "package outside\n\nfunc Value() int { return 2 }\n",
			wantChanged: false,
		},
		{
			name:        "edit inside first target closure changes hash",
			editFile:    filepath.Join("inside", "inside.go"),
			newContent:  "package inside\n\nfunc Value() int { return 2 }\n",
			wantChanged: true,
		},
		{
			name:        "edit inside second target closure changes hash",
			editFile:    filepath.Join("seconddep", "seconddep.go"),
			newContent:  "package seconddep\n\nfunc Value() int { return 2 }\n",
			wantChanged: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			files := map[string]string{
				"go.mod":                                   "module example.test/m\n\ngo 1.27.5\n",
				filepath.Join("root", "root.go"):           "package root\n\nimport \"example.test/m/inside\"\n\nfunc Run() int { return inside.Value() }\n",
				filepath.Join("inside", "inside.go"):       "package inside\n\nfunc Value() int { return 1 }\n",
				filepath.Join("second", "second.go"):       "package second\n\nimport \"example.test/m/seconddep\"\n\nfunc Run() int { return seconddep.Value() }\n",
				filepath.Join("seconddep", "seconddep.go"): "package seconddep\n\nfunc Value() int { return 1 }\n",
				filepath.Join("outside", "outside.go"):     "package outside\n\nfunc Value() int { return 1 }\n",
			}
			for rel, body := range files {
				full := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			targets := []string{"./root", "./second"}
			before, err := hashClosure(t.Context(), dir, targets)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(before, "sha256:") || len(before) != len("sha256:")+64 {
				t.Fatalf("hash = %q, want sha256:<64 hex>", before)
			}
			if err := os.WriteFile(filepath.Join(dir, tc.editFile), []byte(tc.newContent), 0o600); err != nil {
				t.Fatal(err)
			}
			after, err := hashClosure(t.Context(), dir, targets)
			if err != nil {
				t.Fatal(err)
			}
			if got := after != before; got != tc.wantChanged {
				t.Fatalf("changed = %t (before %q, after %q), want %t", got, before, after, tc.wantChanged)
			}
		})
	}
}
