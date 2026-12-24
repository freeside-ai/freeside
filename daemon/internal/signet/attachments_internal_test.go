package signet

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func testBlob(body string) (domain.Digest, []byte) {
	raw := []byte(body)
	return domain.Digest(contentaddr.Sum(raw)), raw
}

func makeDirReadOnly(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // G302: the test must not be able to write temp files into the blob directory
		t.Fatalf("chmod read-only %s: %v", dir, err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700) //nolint:gosec // G302: restores the directory so test cleanup can remove it
	})
}

func TestBlobStorePutAndPutBatchSkipTempFilesAndRedundantDirSyncs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blobs, err := NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}

	syncCalls := 0
	countingSync := func(path string) error {
		syncCalls++
		return atomicfile.SyncDir(path)
	}

	digest, body := testBlob("durable-blob-body")
	created, err := blobs.put(digest, bytes.NewReader(body), countingSync)
	if err != nil || !created {
		t.Fatalf("initial put = %v, %v; want true, nil", created, err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls after initial put = %d, want 1", syncCalls)
	}

	makeDirReadOnly(t, dir)

	created, err = blobs.put(digest, bytes.NewReader(body), countingSync)
	if err != nil || created {
		t.Fatalf("repeat put on read-only dir = %v, %v; want false, nil", created, err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls after repeat put = %d, want 1", syncCalls)
	}

	err = blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
		c, putErr := put(digest, bytes.NewReader(body))
		if putErr != nil || c {
			t.Fatalf("repeat batch put = %v, %v; want false, nil", c, putErr)
		}
		return nil
	}, countingSync)
	if err != nil {
		t.Fatalf("repeat putBatch on read-only dir: %v", err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls after repeat putBatch = %d, want 1", syncCalls)
	}

	if _, err := blobs.put(digest, bytes.NewReader([]byte("tampered")), countingSync); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("put mismatch on existing blob = %v, want ErrDigestMismatch", err)
	}
	if err := blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
		_, putErr := put(digest, bytes.NewReader([]byte("tampered")))
		return putErr
	}, countingSync); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("putBatch mismatch on existing blob = %v, want ErrDigestMismatch", err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls after mismatch rejections = %d, want 1", syncCalls)
	}
}

func TestBlobStorePutBatchFlushesOnceForMultipleNewBlobs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blobs, err := NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}

	syncCalls := 0
	countingSync := func(path string) error {
		syncCalls++
		return atomicfile.SyncDir(path)
	}

	items := []struct {
		digest domain.Digest
		body   []byte
	}{}
	for _, content := range []string{"blob-one", "blob-two", "blob-three"} {
		d, b := testBlob(content)
		items = append(items, struct {
			digest domain.Digest
			body   []byte
		}{digest: d, body: b})
	}

	err = blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
		for _, item := range items {
			created, putErr := put(item.digest, bytes.NewReader(item.body))
			if putErr != nil || !created {
				t.Fatalf("batch put %s = %v, %v; want true, nil", item.digest, created, putErr)
			}
		}
		return nil
	}, countingSync)
	if err != nil {
		t.Fatalf("putBatch: %v", err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls for 3-blob batch = %d, want 1", syncCalls)
	}

	for _, item := range items {
		rc, openErr := blobs.Open(item.digest)
		if openErr != nil {
			t.Fatalf("Open %s: %v", item.digest, openErr)
		}
		got, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil || !bytes.Equal(got, item.body) {
			t.Fatalf("read %s = %q, %v; want %q", item.digest, got, readErr, item.body)
		}
	}
}

func TestBlobStoreFreshInstanceSyncsPreExistingBatchOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seed, err := NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore seed: %v", err)
	}

	d1, b1 := testBlob("pre-existing-1")
	d2, b2 := testBlob("pre-existing-2")
	if _, err := seed.Put(d1, bytes.NewReader(b1)); err != nil {
		t.Fatalf("seed Put 1: %v", err)
	}
	if _, err := seed.Put(d2, bytes.NewReader(b2)); err != nil {
		t.Fatalf("seed Put 2: %v", err)
	}

	fresh, err := NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore fresh: %v", err)
	}
	makeDirReadOnly(t, dir)

	syncCalls := 0
	countingSync := func(path string) error {
		syncCalls++
		return atomicfile.SyncDir(path)
	}

	runBatch := func() error {
		return fresh.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
			for _, item := range []struct {
				digest domain.Digest
				body   []byte
			}{{d1, b1}, {d2, b2}} {
				created, putErr := put(item.digest, bytes.NewReader(item.body))
				if putErr != nil || created {
					t.Fatalf("fresh put %s = %v, %v; want false, nil", item.digest, created, putErr)
				}
			}
			return nil
		}, countingSync)
	}

	if err := runBatch(); err != nil {
		t.Fatalf("first fresh putBatch: %v", err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls after first fresh batch = %d, want 1", syncCalls)
	}

	if err := runBatch(); err != nil {
		t.Fatalf("second fresh putBatch: %v", err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls after second fresh batch = %d, want 1", syncCalls)
	}
}

func TestBlobStoreFailedSyncDirDoesNotRecordDurable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blobs, err := NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}

	d, b := testBlob("unsynced-blob")
	syncErr := errors.New("injected directory sync failure")
	err = blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
		created, putErr := put(d, bytes.NewReader(b))
		if putErr != nil || !created {
			t.Fatalf("put = %v, %v; want true, nil", created, putErr)
		}
		return nil
	}, func(string) error { return syncErr })
	if !errors.Is(err, syncErr) {
		t.Fatalf("putBatch with failing syncDir = %v, want %v", err, syncErr)
	}
	if _, ok := blobs.durable.Load(d); ok {
		t.Fatal("digest recorded in durable after syncDir failure")
	}
	if _, ok := blobs.present.Load(d); ok {
		t.Fatal("digest recorded in present after syncDir failure")
	}

	syncCalls := 0
	err = blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
		created, putErr := put(d, bytes.NewReader(b))
		if putErr != nil || created {
			t.Fatalf("retry put = %v, %v; want false, nil", created, putErr)
		}
		return nil
	}, func(path string) error {
		syncCalls++
		return atomicfile.SyncDir(path)
	})
	if err != nil {
		t.Fatalf("retry putBatch: %v", err)
	}
	if syncCalls != 1 {
		t.Fatalf("syncCalls on retry after failed syncDir = %d, want 1", syncCalls)
	}
	if _, ok := blobs.durable.Load(d); !ok {
		t.Fatal("digest missing from durable after successful retry syncDir")
	}
}

func TestBlobStorePutBatchSyncsPublishedBlobsWhenBatchFailsMidway(t *testing.T) {
	t.Parallel()
	t.Run("syncs directory for published blobs without populating durable", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		blobs, err := NewBlobStore(dir)
		if err != nil {
			t.Fatalf("NewBlobStore: %v", err)
		}

		d1, b1 := testBlob("published-before-failure")
		d2, _ := testBlob("later-failing-blob")
		syncCalls := 0
		err = blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
			created, putErr := put(d1, bytes.NewReader(b1))
			if putErr != nil || !created {
				t.Fatalf("first put = %v, %v; want true, nil", created, putErr)
			}
			_, putErr = put(d2, bytes.NewReader([]byte("mismatched")))
			return putErr
		}, func(path string) error {
			syncCalls++
			return atomicfile.SyncDir(path)
		})
		if !errors.Is(err, ErrDigestMismatch) {
			t.Fatalf("putBatch = %v, want ErrDigestMismatch", err)
		}
		if syncCalls != 1 {
			t.Fatalf("syncCalls after mid-batch failure = %d, want 1", syncCalls)
		}
		if _, ok := blobs.durable.Load(d1); ok {
			t.Fatal("failed batch populated durable for d1")
		}
	})

	t.Run("joins directory sync error with mid-batch failure", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		blobs, err := NewBlobStore(dir)
		if err != nil {
			t.Fatalf("NewBlobStore: %v", err)
		}

		d1, b1 := testBlob("published-before-sync-error")
		d2, _ := testBlob("later-failing-blob-2")
		syncErr := errors.New("injected cleanup sync failure")
		err = blobs.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
			if _, putErr := put(d1, bytes.NewReader(b1)); putErr != nil {
				return putErr
			}
			_, putErr := put(d2, bytes.NewReader([]byte("mismatched")))
			return putErr
		}, func(string) error { return syncErr })
		if !errors.Is(err, ErrDigestMismatch) || !errors.Is(err, syncErr) {
			t.Fatalf("putBatch = %v, want both ErrDigestMismatch and %v", err, syncErr)
		}
	})
}
