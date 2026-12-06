package projectimage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readNPMFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "npm", name)) //nolint:gosec // G304: test-named fixture under testdata.
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestInstallFailureMatchesOnlyCandidateCausedFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		output  []byte
		want    bool
		wantHas string
	}{
		{"npm integrity", readNPMFixture(t, "buildkit-eintegrity.txt"), true, "npm error code EINTEGRITY"},
		{"npm out of sync", readNPMFixture(t, "buildkit-out-of-sync.txt"), true, "npm error code EUSAGE"},
		{"npm network", readNPMFixture(t, "econnreset.txt"), false, ""},
		{"empty", nil, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := installFailure(tc.output)
			if ok != tc.want {
				t.Fatalf("installFailure matched = %v, want %v (lines %q)", ok, tc.want, got)
			}
			if tc.wantHas != "" && !strings.Contains(got, tc.wantHas) {
				t.Fatalf("installFailure lines = %q, want %q", got, tc.wantHas)
			}
		})
	}
}
