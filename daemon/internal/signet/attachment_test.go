package signet_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestNewBlobStoreCreatesNestedDurableRoot(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "state", "attachments", "blobs")
	blobs, err := signet.NewBlobStore(root)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("durable-root")
	digest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(content)))
	if _, err := blobs.Put(digest, bytes.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	if stored, err := blobs.Has(digest); err != nil || !stored {
		t.Fatalf("stored = %t, %v", stored, err)
	}
}

func TestBlobStoreOpenContextRejectsCanceledLookup(t *testing.T) {
	t.Parallel()
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	digest := domain.Digest("sha256:" + strings.Repeat("11", 32))
	if _, err := blobs.OpenContext(ctx, digest); !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenContext = %v, want %v", err, context.Canceled)
	}
}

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

func TestPutStageInputNeverReportsSuccessToACanceledCaller(t *testing.T) {
	t.Parallel()
	f := newConversationFixture(t)
	body := []byte(`{"stage":"input"}`)
	digest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(body)))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.service.PutStageInput(ctx, digest, body); !errors.Is(err, context.Canceled) {
		t.Fatalf("PutStageInput under a canceled caller = %v, want context.Canceled", err)
	}
	if err := f.service.PutStageInput(t.Context(), digest, body); err != nil {
		t.Fatalf("PutStageInput: %v", err)
	}
	if stored, err := f.blobs.Verify(digest); err != nil || !stored {
		t.Fatalf("stored stage input = %t, %v; want verified bytes", stored, err)
	}
}
