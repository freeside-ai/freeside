package signet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type BlobStore struct {
	dir     string
	present sync.Map
	durable sync.Map
}

var ErrDigestMismatch = errors.New("attachment body does not hash to the path digest")

var ErrInvalidDigest = errors.New("attachment digest is not sha256:<64 lowercase hex>")

var ErrBlobNotFound = errors.New("no attachment stored under the digest")

func NewBlobStore(dir string) (*BlobStore, error) {
	if err := makeBlobStoreDirectory(dir, 0o750); err != nil {
		return nil, fmt.Errorf("blob store %q: %w", dir, err)
	}
	return &BlobStore{dir: dir}, nil
}

func makeBlobStoreDirectory(path string, mode fs.FileMode) error {
	return makeBlobStoreDirectoryWithSync(path, mode, atomicfile.SyncDir)
}

func makeBlobStoreDirectoryWithSync(
	path string,
	mode fs.FileMode,
	syncDir func(string) error,
) error {
	var missing []string
	var existing string
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", current)
			}
			existing = current
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		if parent := filepath.Dir(current); parent == current {
			return fmt.Errorf("no existing ancestor for %s", path)
		}
	}
	if err := syncDir(filepath.Dir(existing)); err != nil {
		return err
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], mode); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, statErr := os.Stat(missing[i])
			if statErr != nil {
				return statErr
			}
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", missing[i])
			}
		}
		if err := syncDir(filepath.Dir(missing[i])); err != nil {
			return err
		}
	}
	return nil
}

func (b *BlobStore) blobPath(digest domain.Digest) (string, error) {
	raw, ok := contentaddr.Parse(string(digest))
	if !ok {
		return "", fmt.Errorf("digest %q: %w", digest, ErrInvalidDigest)
	}
	return filepath.Join(b.dir, "sha256-"+raw), nil
}

func (b *BlobStore) Put(digest domain.Digest, r io.Reader) (created bool, err error) {
	return b.put(digest, r, nil)
}

func (b *BlobStore) PutBatch(
	fn func(put func(domain.Digest, io.Reader) (bool, error)) error,
) error {
	return b.putBatch(fn, nil)
}

func (s *Service) PutStageInput(
	ctx context.Context, digest domain.Digest, body []byte,
) error {
	if s.blobs == nil {
		return ErrAttachmentsUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := s.blobs.Put(digest, bytes.NewReader(body)); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Service) DescribeAttachment(
	ctx context.Context, digest domain.Digest,
) (size int64, head []byte, err error) {
	if s.blobs == nil {
		return 0, nil, ErrAttachmentsUnavailable
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	return s.blobs.Describe(digest)
}

func (b *BlobStore) put(
	digest domain.Digest,
	r io.Reader,
	syncDir func(string) error,
) (created bool, err error) {
	err = b.putBatch(func(put func(domain.Digest, io.Reader) (bool, error)) error {
		var putErr error
		created, putErr = put(digest, r)
		return putErr
	}, syncDir)
	if err != nil {
		return false, err
	}
	return created, nil
}

func (b *BlobStore) putBatch(
	fn func(put func(domain.Digest, io.Reader) (bool, error)) error,
	syncDir func(string) error,
) error {
	var needsDirSync bool
	var publishedAny bool
	var newlyDurable []domain.Digest

	put := func(digest domain.Digest, r io.Reader) (bool, error) {
		path, err := b.blobPath(digest)
		if err != nil {
			return false, err
		}

		if _, err := os.Stat(path); err == nil {
			if err := verifyReaderDigest(digest, r); err != nil {
				return false, err
			}
			if _, ok := b.durable.Load(digest); !ok {
				needsDirSync = true
				newlyDurable = append(newlyDurable, digest)
			}
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("attachment %q: %w", digest, err)
		}

		tmp, err := atomicfile.Create(b.dir, "tmp-*")
		if err != nil {
			return false, fmt.Errorf("attachment %q: %w", digest, err)
		}
		defer func() { _ = tmp.Abort() }()

		hasher := sha256.New()
		if _, err := io.Copy(io.MultiWriter(tmp, hasher), r); err != nil {
			return false, fmt.Errorf("attachment %q: %w", digest, err)
		}
		if got := contentaddr.Format(hasher.Sum(nil)); got != string(digest) {
			return false, fmt.Errorf("attachment %q: body hashes to %q: %w", digest, got, ErrDigestMismatch)
		}

		if _, err := os.Stat(path); err == nil {
			if _, ok := b.durable.Load(digest); !ok {
				needsDirSync = true
				newlyDurable = append(newlyDurable, digest)
			}
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("attachment %q: %w", digest, err)
		}

		if err := tmp.CommitWithSync(path, skipBatchDirSync); err != nil {
			return false, fmt.Errorf("attachment %q: %w", digest, err)
		}
		publishedAny = true
		needsDirSync = true
		newlyDurable = append(newlyDurable, digest)
		return true, nil
	}

	if err := fn(put); err != nil {
		if publishedAny {
			if syncErr := b.syncDirectory(syncDir); syncErr != nil {
				return errors.Join(err, fmt.Errorf("sync attachment directory: %w", syncErr))
			}
		}
		return err
	}
	if needsDirSync {
		if err := b.syncDirectory(syncDir); err != nil {
			return fmt.Errorf("sync attachment directory: %w", err)
		}
		for _, digest := range newlyDurable {
			b.durable.Store(digest, struct{}{})
			b.present.Store(digest, struct{}{})
		}
	}
	return nil
}

func verifyReaderDigest(digest domain.Digest, r io.Reader) error {
	hasher := sha256.New()
	if _, err := io.Copy(hasher, r); err != nil {
		return fmt.Errorf("attachment %q: %w", digest, err)
	}
	if got := contentaddr.Format(hasher.Sum(nil)); got != string(digest) {
		return fmt.Errorf("attachment %q: body hashes to %q: %w", digest, got, ErrDigestMismatch)
	}
	return nil
}

func skipBatchDirSync(string) error {
	return nil
}

func (b *BlobStore) syncDirectory(syncDir func(string) error) error {
	if syncDir != nil {
		return syncDir(b.dir)
	}
	return atomicfile.SyncDir(b.dir)
}

func (b *BlobStore) Open(digest domain.Digest) (io.ReadCloser, error) {
	return b.OpenContext(context.Background(), digest)
}

func (b *BlobStore) OpenContext(
	ctx context.Context, digest domain.Digest,
) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := b.blobPath(digest)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path) //nolint:gosec // path derives from the strict digest form blobPath enforces
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("attachment %q: %w", digest, ErrBlobNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("attachment %q: %w", digest, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func (b *BlobStore) Has(digest domain.Digest) (bool, error) {
	path, err := b.blobPath(digest)
	if err != nil {
		return false, err
	}
	if _, ok := b.present.Load(digest); ok {
		return true, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("attachment %q: %w", digest, err)
	}
	b.present.Store(digest, struct{}{})
	return true, nil
}

func (b *BlobStore) Describe(digest domain.Digest) (size int64, head []byte, err error) {
	path, err := b.blobPath(digest)
	if err != nil {
		return 0, nil, err
	}
	f, err := os.Open(path) //nolint:gosec // path derives from the strict digest form blobPath enforces
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil, fmt.Errorf("attachment %q: %w", digest, ErrBlobNotFound)
	}
	if err != nil {
		return 0, nil, fmt.Errorf("attachment %q: %w", digest, err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return 0, nil, fmt.Errorf("attachment %q: %w", digest, err)
	}
	head, err = io.ReadAll(io.LimitReader(f, domain.SniffTaskAttachmentHeadBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("attachment %q: %w", digest, err)
	}
	return info.Size(), head, nil
}

func (b *BlobStore) Verify(digest domain.Digest) (bool, error) {
	body, err := b.Open(digest)
	if errors.Is(err, ErrBlobNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	hasher := sha256.New()
	_, copyErr := io.Copy(hasher, body)
	closeErr := body.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return false, fmt.Errorf("attachment %q: verify: %w", digest, err)
	}
	got := contentaddr.Format(hasher.Sum(nil))
	return got == string(digest), nil
}

func (s *Service) hasAttachment(digest domain.Digest) (bool, error) {
	if s.blobs == nil {
		return false, ErrAttachmentsUnavailable
	}
	return s.blobs.Has(digest)
}
