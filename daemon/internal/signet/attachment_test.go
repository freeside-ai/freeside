package signet_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestGetAttachmentServesStoredBytes(t *testing.T) {
	t.Parallel()
	f := newConversationFixture(t)
	handler := signet.NewHTTPHandler(f.service, headerDeviceAuthorizer)

	blob := []byte("card-image-bytes")
	digest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(blob)))
	if _, err := f.blobs.Put(digest, bytes.NewReader(blob)); err != nil {
		t.Fatalf("Put blob: %v", err)
	}

	get := func(path, device string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if device != "" {
			req.Header.Set("X-Test-Device", device)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	t.Run("stored digest serves verbatim octet-stream", func(t *testing.T) {
		rec := get("/attachments/"+string(digest), "device-1")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Fatalf("Content-Type = %q, want application/octet-stream", ct)
		}
		if !bytes.Equal(rec.Body.Bytes(), blob) {
			t.Fatalf("body = %q, want %q", rec.Body.Bytes(), blob)
		}
	})

	t.Run("unknown digest returns the contract 404", func(t *testing.T) {
		unknown := "sha256:" + strings.Repeat("11", 32)
		rec := get("/attachments/"+unknown, "device-1")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET unknown = %d, want 404: %s", rec.Code, rec.Body.String())
		}
		if want := "{\"message\":\"not found\"}\n"; rec.Body.String() != want {
			t.Fatalf("404 body = %q, want %q", rec.Body.String(), want)
		}
	})

	t.Run("missing device credential is rejected before the store", func(t *testing.T) {
		rec := get("/attachments/"+string(digest), "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET unauthenticated = %d, want 401: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestDescribeAttachmentSizesAndSniffsWithoutAStoreFailsClosed(t *testing.T) {
	t.Parallel()
	f := newConversationFixture(t)
	blob := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte("p"), 4096)...)
	digest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(blob)))
	if _, err := f.blobs.Put(digest, bytes.NewReader(blob)); err != nil {
		t.Fatal(err)
	}
	size, head, err := f.service.DescribeAttachment(t.Context(), digest)
	if err != nil || size != int64(len(blob)) || !bytes.HasPrefix(blob, head) ||
		domain.SniffTaskAttachmentMediaType(head) != domain.TaskAttachmentMediaPNG {
		t.Fatalf("DescribeAttachment = %d, %q, %v", size, head, err)
	}
	missing := domain.Digest("sha256:" + strings.Repeat("22", 32))
	if _, _, err := f.service.DescribeAttachment(t.Context(), missing); !errors.Is(err, signet.ErrBlobNotFound) {
		t.Fatalf("missing blob = %v, want ErrBlobNotFound", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := f.service.DescribeAttachment(ctx, digest); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled describe = %v", err)
	}
	if _, _, err := signet.NewService(f.store).DescribeAttachment(t.Context(), digest); !errors.Is(err, signet.ErrAttachmentsUnavailable) {
		t.Fatalf("describe without a blob store = %v, want ErrAttachmentsUnavailable", err)
	}
}

func TestHTTPAttachmentUploadTakesUpToThirtyTwoMiBPastTheCommandCap(t *testing.T) {
	t.Parallel()
	f := newConversationFixture(t)
	handler := signet.NewHTTPHandler(f.service, headerDeviceAuthorizer)
	put := func(blob []byte) *httptest.ResponseRecorder {
		digest := "sha256:" + hex.EncodeToString(sha256sum(blob))
		req := httptest.NewRequest(http.MethodPut, "/attachments/"+digest, bytes.NewReader(blob))
		req.Header.Set("X-Test-Device", "device-1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := put(bytes.Repeat([]byte("a"), 32<<20)); rec.Code != http.StatusCreated {
		t.Errorf("32 MiB upload = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if rec := put(bytes.Repeat([]byte("b"), (32<<20)+1)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("32 MiB + 1 upload = %d %s, want 413", rec.Code, rec.Body.String())
	}
}

func TestBlobStoreHasRemembersPresentDigestsAndRechecksAbsentOnes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := signet.NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	writer, err := signet.NewBlobStore(dir)
	if err != nil {
		t.Fatalf("NewBlobStore writer: %v", err)
	}

	blobA := []byte("blob-a")
	hexA := hex.EncodeToString(sha256sum(blobA))
	digestA := domain.Digest("sha256:" + hexA)
	pathA := filepath.Join(dir, "sha256-"+hexA)

	present, err := store.Has(digestA)
	if err != nil || present {
		t.Fatalf("Has(A) before write = %v, %v, want false, nil", present, err)
	}

	if _, err := writer.Put(digestA, bytes.NewReader(blobA)); err != nil {
		t.Fatalf("writer Put(A): %v", err)
	}
	present, err = store.Has(digestA)
	if err != nil || !present {
		t.Fatalf("Has(A) after external write = %v, %v, want true, nil", present, err)
	}

	if err := os.Remove(pathA); err != nil {
		t.Fatalf("Remove(A): %v", err)
	}
	present, err = store.Has(digestA)
	if err != nil || !present {
		t.Fatalf("Has(A) after removal = %v, %v, want true, nil", present, err)
	}

	blobB := []byte("blob-b")
	hexB := hex.EncodeToString(sha256sum(blobB))
	digestB := domain.Digest("sha256:" + hexB)
	pathB := filepath.Join(dir, "sha256-"+hexB)

	if _, err := store.Put(digestB, bytes.NewReader(blobB)); err != nil {
		t.Fatalf("Put(B): %v", err)
	}
	if err := os.Remove(pathB); err != nil {
		t.Fatalf("Remove(B): %v", err)
	}
	present, err = store.Has(digestB)
	if err != nil || !present {
		t.Fatalf("Has(B) after Put and removal = %v, %v, want true, nil", present, err)
	}

	blobC := []byte("blob-c")
	digestC := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(blobC)))
	if _, err := store.Put(digestC, bytes.NewReader([]byte("wrong-body"))); !errors.Is(err, signet.ErrDigestMismatch) {
		t.Fatalf("Put(C) mismatch = %v, want ErrDigestMismatch", err)
	}
	present, err = store.Has(digestC)
	if err != nil || present {
		t.Fatalf("Has(C) after failed Put = %v, %v, want false, nil", present, err)
	}

	const workers = 8
	sharedBlob := []byte("concurrent-shared")
	sharedDigest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(sharedBlob)))
	batchSharedBlob := []byte("concurrent-batch-shared")
	batchSharedDigest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(batchSharedBlob)))
	errCh := make(chan error, workers*5)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ownBlob := fmt.Appendf(nil, "concurrent-worker-%d", id)
			ownDigest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(ownBlob)))
			batchOwnBlob := fmt.Appendf(nil, "concurrent-batch-worker-%d", id)
			batchOwnDigest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(batchOwnBlob)))
			if _, err := store.Put(ownDigest, bytes.NewReader(ownBlob)); err != nil {
				errCh <- fmt.Errorf("worker %d Put own: %w", id, err)
				return
			}
			if _, err := store.Put(sharedDigest, bytes.NewReader(sharedBlob)); err != nil {
				errCh <- fmt.Errorf("worker %d Put shared: %w", id, err)
				return
			}
			if err := store.PutBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
				if _, err := put(batchOwnDigest, bytes.NewReader(batchOwnBlob)); err != nil {
					return err
				}
				if _, err := put(batchSharedDigest, bytes.NewReader(batchSharedBlob)); err != nil {
					return err
				}
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("worker %d PutBatch: %w", id, err)
				return
			}
			for _, d := range []domain.Digest{ownDigest, sharedDigest, batchOwnDigest, batchSharedDigest, digestA, digestB, digestC} {
				if _, err := store.Has(d); err != nil {
					errCh <- fmt.Errorf("worker %d Has %s: %w", id, d, err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}
