package ward

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestWalkRootReportsTheRootAsDotAndDescendsOnlyWhereVisitAsks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, p := range []string{"keep/inner", "skip/inner"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"keep/inner/f", "skip/inner/f", "top"} {
		if err := os.WriteFile(filepath.Join(dir, p), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	var visited []string
	err = walkRoot(root, func(rel string, _ fs.DirEntry) (bool, error) {
		visited = append(visited, rel)
		return rel != "skip", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".", "keep", "keep/inner", "keep/inner/f", "skip", "top"}
	if !slices.Equal(visited, want) {
		t.Fatalf("walkRoot visited %q, want %q", visited, want)
	}
}
