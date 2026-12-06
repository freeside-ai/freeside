package golden

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files under testdata/ from test output")

func Assert(t *testing.T, name string, got []byte) {
	t.Helper()

	path := filepath.Join("testdata", name+".golden")

	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("golden: create testdata dir: %v", err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatalf("golden: write %s: %v", path, err)
		}
		return
	}

	want, err := os.ReadFile(path) //nolint:gosec // test-only path from a caller-controlled fixture name
	if err != nil {
		t.Fatalf("golden: read %s (run `go test -update` to create it): %v", path, err)
	}

	if !bytes.Equal(got, want) {
		t.Errorf("golden: %s mismatch\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}
