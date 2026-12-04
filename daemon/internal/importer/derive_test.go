package importer

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

// TestUnderAnyOpaque pins the round-9 P2 rewrite: suppression keys on a
// base path's own ancestors (O(depth)), and a prefix collision (opaque
// "a" vs base "ab/x") does not falsely suppress.
func TestUnderAnyOpaque(t *testing.T) {
	t.Parallel()
	opaque := map[string]struct{}{"sub": {}, "a/b": {}}
	cases := []struct {
		path string
		want bool
	}{
		{"sub/inner.txt", true}, // directly under opaque "sub"
		{"sub/deep/x", true},    // deeper under opaque "sub"
		{"a/b/c", true},         // under opaque "a/b"
		{"sub", false},          // the opaque path itself is not "under" it
		{"submarine/x", false},  // prefix collision: not under "sub/"
		{"a/bc/x", false},       // prefix collision: not under "a/b/"
		{"other/x", false},      // unrelated
		{"a/b", false},          // the opaque path itself
	}
	for _, tc := range cases {
		if got := underAnyOpaque(opaque, tc.path); got != tc.want {
			t.Errorf("underAnyOpaque(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	if underAnyOpaque(map[string]struct{}{}, "a/b/c") {
		t.Error("empty opaque set must suppress nothing")
	}
}

func TestDeriveRegularRefusesASHA1MatchWithBaseThatDiffersBySHA256(t *testing.T) {
	t.Parallel()
	checkout, base := initBaseRepo(t, map[string]string{"a.txt": "base\n"})
	g := newTestRunner(t, checkout, testImportOptions(base))
	baseOID := rungit(t, checkout, "rev-parse", base+":a.txt")
	mode, size, digest := "0644", int64(len("forged\n")), sha256Digest("forged\n")
	entry := export.Entry{Path: "a.txt", Kind: export.EntryRegular, Mode: &mode, Size: &size, Digest: &digest}
	blobs := map[export.Digest]blobInfo{digest: {size: size, gitOID: baseOID}}
	_, _, err := deriveRegular(t.Context(), g, map[string]treeEntry{"a.txt": {mode: "100644", oid: baseOID}}, entry, blobs)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("deriveRegular = %v, want ErrDigestMismatch for a SHA-1 match whose bytes differ", err)
	}
}
