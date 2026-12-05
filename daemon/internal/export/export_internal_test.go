package export

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// TestBlobAllowedOverflow: a hostile size near MaxInt64 must not wrap the
// aggregate-budget arithmetic negative and slip past the cap. The blob-count
// rows check that budget refuses exactly once it is spent.
func TestBlobAllowedOverflow(t *testing.T) {
	cases := []struct {
		name    string
		size    int64
		written int64
		blobs   int
		opts    Options
		want    bool
	}{
		{"within budget", 10, 5, 0, Options{MaxTotalBlobBytes: 20}, true},
		{"exactly remaining headroom", 15, 5, 0, Options{MaxTotalBlobBytes: 20}, true},
		{"over remaining headroom", 16, 5, 0, Options{MaxTotalBlobBytes: 20}, false},
		{"hostile size would wrap a sum", math.MaxInt64, 5, 0, Options{MaxTotalBlobBytes: 20}, false},
		{"hostile size with budget disabled", math.MaxInt64, 5, 0, Options{}, true},
		{"per-file cap still applies", math.MaxInt64, 0, 0, Options{MaxBlobBytes: 100, MaxTotalBlobBytes: 0}, false},
		{"below blob count", 1, 0, 2, Options{MaxBlobs: 3}, true},
		{"at blob count", 1, 0, 3, Options{MaxBlobs: 3}, false},
		{"blob count disabled", 1, 0, 3, Options{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := blobAllowed(tc.size, tc.written, tc.blobs, tc.opts); got != tc.want {
				t.Fatalf("blobAllowed(%d, %d, %d, %+v) = %v, want %v", tc.size, tc.written, tc.blobs, tc.opts, got, tc.want)
			}
		})
	}
}

func TestBlobWriterNeverTrustsAPreexistingDigestFile(t *testing.T) {
	out := t.TempDir()
	bw, err := newBlobWriter(out, "blobs")
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("payload")
	sum := sha256.Sum256(content)
	stale := filepath.Join(out, "blobs", "sha256", hex.EncodeToString(sum[:]))
	if err := os.WriteFile(stale, []byte("not the advertised bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := bw.digestAndStore(fstest.MapFS{"a.txt": {Data: content}}, "a.txt", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.stored {
		t.Fatal("a digest-named file this writer did not write counted as stored")
	}
}

type hugeSizeFS struct {
	fstest.MapFS
	huge string
}

func (h hugeSizeFS) Lstat(name string) (fs.FileInfo, error) {
	info, err := h.MapFS.Lstat(name)
	if err != nil || name != h.huge {
		return info, err
	}
	return hugeInfo{info}, nil
}

type hugeInfo struct{ fs.FileInfo }

func (hugeInfo) Size() int64 { return math.MaxInt64 - 2 }

func TestEvidenceBudgetComparesAgainstRemainingHeadroom(t *testing.T) {
	descriptor := `{"version":"` + EvidenceSourceVersion + `","sources":[` +
		`{"label":"a","media_type":"image/png","path":".freeside-evidence/a.png","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"},` +
		`{"label":"b","media_type":"image/png","path":".freeside-evidence/b.png","head_binding":"head_independent","sensitivity_class":"normal","producer_invocation_id":"r"}]}`
	fsys := hugeSizeFS{MapFS: fstest.MapFS{
		EvidenceDescriptorPath:     {Data: []byte(descriptor)},
		".freeside-evidence/a.png": {Data: []byte("aaaaa")},
		".freeside-evidence/b.png": {Data: []byte("b")},
	}, huge: ".freeside-evidence/b.png"}
	_, err := resolveEvidence(fsys, Options{MaxEvidenceTotalBytes: 10})
	if !errors.Is(err, ErrEvidenceBudgetExhausted) {
		t.Fatalf("resolveEvidence = %v, want ErrEvidenceBudgetExhausted", err)
	}
}
