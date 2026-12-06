package importer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

type blobSpec struct {
	path    string
	content string
	mode    string
	omitted bool
}

func sha256Digest(content string) export.Digest {
	sum := sha256.Sum256([]byte(content))
	return export.Digest("sha256:" + hex.EncodeToString(sum[:]))
}

func buildHandoff(t *testing.T, specs []blobSpec) string {
	t.Helper()
	dir := t.TempDir()
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o750); err != nil {
		t.Fatal(err)
	}
	entries := make([]export.Entry, 0, len(specs))
	for _, s := range specs {
		mode := s.mode
		if mode == "" {
			mode = "0644"
		}
		size := int64(len(s.content))
		digest := sha256Digest(s.content)
		entries = append(entries, export.Entry{
			Path: s.path, Kind: export.EntryRegular,
			Mode: &mode, Size: &size, Digest: &digest, BlobOmitted: s.omitted,
		})
		if !s.omitted {
			name := filepath.Join(blobDir, string(digest)[len("sha256:"):])
			if err := os.WriteFile(name, []byte(s.content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	m := export.Manifest{Version: export.ManifestVersion, Entries: entries}
	body, err := m.Encode()
	if err != nil {
		t.Fatalf("encode fixture manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func loadFixtureManifest(t *testing.T, dir string) export.Manifest {
	t.Helper()
	m, err := loadManifest(dir, Policy{}.withDefaults())
	if err != nil {
		t.Fatalf("fixture manifest failed intake: %v", err)
	}
	return m
}

func verifyBlobsForTest(t *testing.T, dir string, m export.Manifest, pol Policy) (map[export.Digest]blobInfo, error) {
	t.Helper()
	repo, _, err := verifyBlobs(dir, t.TempDir(), m, export.EvidenceManifest{}, false, false, pol)
	return repo, err
}

func TestVerifyBlobsClean(t *testing.T) {
	t.Parallel()
	dir := buildHandoff(t, []blobSpec{
		{path: "a.txt", content: "hello\n"},
		{path: "b/copy.txt", content: "hello\n"},
		{path: "c.bin", content: "\x00\x01\x02"},
	})
	blobs, err := verifyBlobsForTest(t, dir, loadFixtureManifest(t, dir), Policy{}.withDefaults())
	if err != nil {
		t.Fatalf("verifyBlobs: %v", err)
	}
	if len(blobs) != 2 {
		t.Fatalf("got %d verified blobs, want 2 (dedup)", len(blobs))
	}
	const helloOID = "ce013625030ba8dba906f756967f9e9ca394464a"
	info := blobs[sha256Digest("hello\n")]
	if info.gitOID != helloOID || info.size != 6 {
		t.Fatalf("hello blob info = %+v, want oid %s size 6", info, helloOID)
	}
}

const smallDirBatch = 8

func TestVerifyBlobsManyBatches(t *testing.T) {
	t.Parallel()
	specs := make([]blobSpec, 0, 60)
	for i := range 60 {
		specs = append(specs, blobSpec{path: fmt.Sprintf("f%05d.txt", i), content: fmt.Sprintf("content-%d\n", i)})
	}
	dir := buildHandoff(t, specs)
	blobs, err := verifyBlobsForTest(t, dir, loadFixtureManifest(t, dir), Policy{dirBatch: smallDirBatch}.withDefaults())
	if err != nil {
		t.Fatalf("verifyBlobs across %d blobs: %v", len(specs), err)
	}
	if len(blobs) != len(specs) {
		t.Fatalf("verified %d blobs, want %d", len(blobs), len(specs))
	}
}

func TestVerifyBlobsRejectsOrphanAmongMany(t *testing.T) {
	t.Parallel()
	specs := make([]blobSpec, 0, 60)
	for i := range 60 {
		specs = append(specs, blobSpec{path: fmt.Sprintf("f%05d.txt", i), content: fmt.Sprintf("c-%d\n", i)})
	}
	dir := buildHandoff(t, specs)
	m := loadFixtureManifest(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "blobs", "sha256", "deadbeef"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBlobsForTest(t, dir, m, Policy{dirBatch: smallDirBatch}.withDefaults()); !errors.Is(err, ErrOrphanBlob) {
		t.Fatalf("verifyBlobs = %v, want %v", err, ErrOrphanBlob)
	}
}

func TestVerifyBlobsRejectsOverCap(t *testing.T) {
	t.Parallel()
	t.Run("per-file cap", func(t *testing.T) {
		dir := buildHandoff(t, []blobSpec{{path: "a.txt", content: "hello\n"}})
		m := loadFixtureManifest(t, dir)
		pol := Policy{MaxBlobBytes: 3}.withDefaults()
		if _, err := verifyBlobsForTest(t, dir, m, pol); !errors.Is(err, ErrBlobTooLarge) {
			t.Fatalf("verifyBlobs = %v, want %v", err, ErrBlobTooLarge)
		}
	})
	t.Run("total cap", func(t *testing.T) {
		dir := buildHandoff(t, []blobSpec{
			{path: "a.txt", content: "aaaa\n"},
			{path: "b.txt", content: "bbbb\n"},
		})
		m := loadFixtureManifest(t, dir)
		pol := Policy{MaxTotalBytes: 7}.withDefaults()
		if _, err := verifyBlobsForTest(t, dir, m, pol); !errors.Is(err, ErrBlobTooLarge) {
			t.Fatalf("verifyBlobs = %v, want %v", err, ErrBlobTooLarge)
		}
	})
	t.Run("dedup counts once", func(t *testing.T) {
		dir := buildHandoff(t, []blobSpec{
			{path: "a.txt", content: "hello\n"},
			{path: "b.txt", content: "hello\n"},
		})
		m := loadFixtureManifest(t, dir)
		pol := Policy{MaxTotalBytes: 7}.withDefaults()
		if _, err := verifyBlobsForTest(t, dir, m, pol); err != nil {
			t.Fatalf("verifyBlobs = %v, want nil (dedup counts once)", err)
		}
	})
}

func TestVerifyBlobsEmptyStore(t *testing.T) {
	t.Parallel()
	dir := buildHandoff(t, nil)
	blobs, err := verifyBlobsForTest(t, dir, loadFixtureManifest(t, dir), Policy{}.withDefaults())
	if err != nil || len(blobs) != 0 {
		t.Fatalf("verifyBlobs = %v, %v; want empty, nil", blobs, err)
	}
}

func TestVerifyBlobsRejects(t *testing.T) {
	t.Parallel()
	digestOf := sha256Digest
	cases := []struct {
		name   string
		mutate func(t *testing.T, dir string)
		want   error
	}{
		{
			name: "tampered blob content",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				name := filepath.Join(dir, "blobs", "sha256", string(digestOf("hello\n"))[len("sha256:"):])
				if err := os.WriteFile(name, []byte("HELLO\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrDigestMismatch,
		},
		{
			name: "truncated blob",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				name := filepath.Join(dir, "blobs", "sha256", string(digestOf("hello\n"))[len("sha256:"):])
				if err := os.WriteFile(name, []byte("hell"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrSizeMismatch,
		},
		{
			name: "oversized blob",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				name := filepath.Join(dir, "blobs", "sha256", string(digestOf("hello\n"))[len("sha256:"):])
				big := append([]byte("hello\n"), make([]byte, 8<<20)...)
				if err := os.WriteFile(name, big, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrSizeMismatch,
		},
		{
			name: "missing blob",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				name := filepath.Join(dir, "blobs", "sha256", string(digestOf("hello\n"))[len("sha256:"):])
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrMissingBlob,
		},
		{
			name: "orphan blob file",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				name := filepath.Join(dir, "blobs", "sha256", "deadbeef")
				if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrOrphanBlob,
		},
		{
			name: "stray root entry",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "evil"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrOrphanBlob,
		},
		{
			name: "stray blob-store directory",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(dir, "blobs", "md5"), 0o750); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrOrphanBlob,
		},
		{
			name: "symlink in blob store",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				real := filepath.Join(dir, "blobs", "sha256", string(digestOf("hello\n"))[len("sha256:"):])
				if err := os.Remove(real); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/etc/passwd", real); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrOrphanBlob,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := buildHandoff(t, []blobSpec{{path: "a.txt", content: "hello\n"}})
			m := loadFixtureManifest(t, dir)
			tc.mutate(t, dir)
			_, err := verifyBlobsForTest(t, dir, m, Policy{}.withDefaults())
			if !errors.Is(err, tc.want) {
				t.Fatalf("verifyBlobs error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestVerifyBlobsRejectsOmittedBlobPresent(t *testing.T) {
	t.Parallel()
	dir := buildHandoff(t, []blobSpec{{path: "big.bin", content: "oversized", omitted: true}})
	name := filepath.Join(dir, "blobs", "sha256", string(sha256Digest("oversized"))[len("sha256:"):])
	if err := os.WriteFile(name, []byte("oversized"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := verifyBlobsForTest(t, dir, loadFixtureManifest(t, dir), Policy{}.withDefaults())
	if !errors.Is(err, ErrOrphanBlob) {
		t.Fatalf("verifyBlobs error = %v, want %v", err, ErrOrphanBlob)
	}
}

func TestOpenDirectoryRejectsSpecialDirectory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		plant func(t *testing.T, path string)
	}{
		{
			name: "symlink",
			plant: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "fifo",
			plant: func(t *testing.T, path string) {
				t.Helper()
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Skipf("mkfifo unsupported: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "replaced")
			tc.plant(t, path)
			done := make(chan error, 1)
			go func() {
				d, err := openDirectory(path, ErrHandoffUnreadable)
				if d != nil {
					_ = d.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
					t.Fatalf("openDirectory = %v, want ELOOP or ENOTDIR", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("openDirectory blocked on a replaced handoff directory")
			}
		})
	}
}

func TestOpenDirectoryAtPinsAndRejectsChildren(t *testing.T) {
	t.Parallel()
	rootPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootPath, "blobs", "sha256"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := openDirectory(rootPath, ErrHandoffUnreadable)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	blobs, err := openDirectoryAt(root, "blobs", ErrHandoffUnreadable)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })

	if err := os.Rename(filepath.Join(rootPath, "blobs"), filepath.Join(rootPath, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(rootPath, "blobs")); err != nil {
		t.Fatal(err)
	}
	sha256, err := openDirectoryAt(blobs, "sha256", ErrHandoffUnreadable)
	if err != nil {
		t.Fatalf("open child of pinned parent: %v", err)
	}
	_ = sha256.Close()
	if _, err := openDirectoryAt(root, "blobs", ErrHandoffUnreadable); !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("open swapped symlink child = %v, want ELOOP or ENOTDIR", err)
	}
}

func TestVerifyBlobsRejectsConflictingSizes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o750); err != nil {
		t.Fatal(err)
	}
	digest := sha256Digest("hello\n")
	mode := "0644"
	size6, size7 := int64(6), int64(7)
	m := export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{
		{Path: "a.txt", Kind: export.EntryRegular, Mode: &mode, Size: &size6, Digest: &digest},
		{Path: "b.txt", Kind: export.EntryRegular, Mode: &mode, Size: &size7, Digest: &digest},
	}}
	_, err := verifyBlobsForTest(t, dir, m, Policy{}.withDefaults())
	if !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("verifyBlobs error = %v, want %v", err, ErrSizeMismatch)
	}
}

func TestVerifyBlobsTreatsABlobStoreWithoutSHA256DirAsMissing(t *testing.T) {
	t.Parallel()
	dir := buildHandoff(t, []blobSpec{{path: "a.txt", content: "hello\n"}})
	if err := os.RemoveAll(filepath.Join(dir, "blobs", "sha256")); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyBlobsForTest(t, dir, loadFixtureManifest(t, dir), Policy{}.withDefaults()); !errors.Is(err, ErrMissingBlob) {
		t.Fatalf("verifyBlobs = %v, want ErrMissingBlob", err)
	}
}

func TestScanOpenDirBatchedStopsWithoutReadingTheRestOfTheListing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i := range 6 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d, err := openDirectory(dir, ErrHandoffUnreadable)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	stop := errors.New("stop")
	seen := 0
	err = scanOpenDirBatched(d, dir, 2, ErrHandoffUnreadable, func(os.DirEntry) error {
		seen++
		return stop
	})
	if !errors.Is(err, stop) || seen != 1 {
		t.Fatalf("scan = %v after %d entries, want the first fn error after 1", err, seen)
	}
	rest, err := d.ReadDir(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) != 4 {
		t.Fatalf("%d entries left unread, want 4: the scan must read only one batch of 2", len(rest))
	}
}

type countingWriter struct{ n int64 }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

func TestVerifyBlobToReadsAtMostOneBytePastTheClaimedSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	digest := sha256Digest("hello\n")
	big := append([]byte("hello\n"), make([]byte, 8<<20)...)
	if err := os.WriteFile(filepath.Join(dir, string(digest)[len("sha256:"):]), big, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := openDirectory(dir, ErrHandoffUnreadable)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	var dst countingWriter
	if _, err := verifyBlobTo(d, digest, 6, &dst); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("verifyBlobTo = %v, want ErrSizeMismatch", err)
	}
	if dst.n != 7 {
		t.Fatalf("streamed %d bytes of an oversized blob, want 7 (claimed size plus one)", dst.n)
	}
}

func TestAccumulateNeededRefusesATotalPastTheCapWithoutWrapping(t *testing.T) {
	t.Parallel()
	needed := map[export.Digest]int64{}
	var total int64
	half := int64(math.MaxInt64/2 + 1)
	if err := accumulateNeeded(needed, &total, sha256Digest("a"), half, math.MaxInt64, math.MaxInt64); err != nil {
		t.Fatalf("first blob: %v", err)
	}
	if err := accumulateNeeded(needed, &total, sha256Digest("b"), half, math.MaxInt64, math.MaxInt64); !errors.Is(err, ErrBlobTooLarge) {
		t.Fatalf("second blob = %v, want %v", err, ErrBlobTooLarge)
	}
}
