package buildcache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	archiveName = "cache.tar"
	recordName  = "record.json"
	finderName  = ".DS_Store"

	stagingPrefix  = ".staging-"
	removingPrefix = ".removing-"
)

const Retain = 4

var cacheName = regexp.MustCompile(`^[0-9a-f]{64}$`)

type Store struct {
	dir    string
	logger *slog.Logger
	max    limits
	mu     sync.Mutex
}

func Open(dir string, logger *slog.Logger) (*Store, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, fmt.Errorf("build cache directory %q is not absolute and clean", dir)
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create build cache directory: %w", err)
	}
	s := &Store{dir: dir, logger: logger, max: defaultLimits}
	root, err := openRealDir(dir)
	if err != nil {
		return nil, fmt.Errorf("open build cache directory: %w", err)
	}
	defer root.Close() //nolint:errcheck // nothing is written through it after this
	names, err := sortedNames(root)
	if err != nil {
		return nil, fmt.Errorf("list build cache directory: %w", err)
	}
	for _, name := range names {
		if !strings.HasPrefix(name, stagingPrefix) && !strings.HasPrefix(name, removingPrefix) {
			continue
		}
		if err := removeCacheDir(root, name); err != nil {
			logger.Warn("leftover build cache was not removed", "name", name, "error", err)
		}
	}
	return s, nil
}

func (s *Store) Put(ctx context.Context, workDir string, binding Binding, builtAt time.Time) (Record, error) {
	if err := binding.validate(); err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := openRealDir(s.dir)
	if err != nil {
		return Record{}, err
	}
	defer root.Close() //nolint:errcheck // every file is closed before this
	staging, err := os.MkdirTemp(s.dir, stagingPrefix)
	if err != nil {
		return Record{}, fmt.Errorf("stage build cache: %w", err)
	}
	name := filepath.Base(staging)
	record, err := s.put(ctx, root, name, workDir, binding, builtAt)
	if err != nil {
		if removeErr := removeCacheDir(root, name); removeErr != nil {
			s.logger.Warn("failed build cache was not removed", "name", name, "error", removeErr)
		}
		return Record{}, fmt.Errorf("store build cache: %w", err)
	}
	return record, nil
}

func (s *Store) put(
	ctx context.Context, root *os.Root, staging, workDir string, binding Binding, builtAt time.Time,
) (Record, error) {
	archive, err := root.OpenFile(filepath.Join(staging, archiveName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Record{}, err
	}
	written, err := writeArchive(ctx, workDir, archive, s.max)
	if err == nil {
		err = archive.Sync()
	}
	if err := errors.Join(err, archive.Close()); err != nil {
		return Record{}, err
	}
	record := Record{
		Binding: binding, ArchiveSHA256: written.sha256, ArchiveBytes: written.bytes,
		BuiltAt: builtAt.UTC().Truncate(time.Second),
	}
	body, digest, err := record.encode()
	if err != nil {
		return Record{}, err
	}
	file, err := root.OpenFile(filepath.Join(staging, recordName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Record{}, err
	}
	_, err = file.Write(body)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return Record{}, err
	}
	record.Digest = digest
	if err := root.Rename(staging, contentaddr.Hex(string(digest))); err != nil {
		return Record{}, err
	}
	return record, nil
}

func (s *Store) List(repositoryID int64) ([]Record, error) {
	root, err := openRealDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("open build cache directory: %w", err)
	}
	defer root.Close() //nolint:errcheck // read-only handle
	return s.list(root, repositoryID)
}

func (s *Store) list(root *os.Root, repositoryID int64) ([]Record, error) {
	names, err := sortedNames(root)
	if err != nil {
		return nil, fmt.Errorf("list build caches: %w", err)
	}
	var records []Record
	for _, name := range names {
		if !cacheName.MatchString(name) {
			continue
		}
		record, err := readRecord(root, name)
		if err != nil {
			s.logger.Warn("stored build cache left out", "name", name, "error", err)
			continue
		}
		if record.RepositoryID == repositoryID {
			records = append(records, record)
		}
	}
	slices.SortStableFunc(records, func(a, b Record) int { return b.BuiltAt.Compare(a.BuiltAt) })
	return records, nil
}

func (s *Store) Unpack(ctx context.Context, record Record, dst string) (err error) {
	if err := record.validate(); err != nil {
		return err
	}
	root, err := openRealDir(s.dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // read-only handle
	archive, err := openFile(root, contentaddr.Hex(string(record.Digest)), archiveName)
	if err != nil {
		return fmt.Errorf("open build cache %s: %w", record.Digest, err)
	}
	defer archive.Close() //nolint:errcheck // read-only handle
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dst))
		}
	}()
	got, err := readArchive(ctx, archive, dst, s.max)
	if err != nil {
		return fmt.Errorf("unpack build cache %s: %w", record.Digest, err)
	}
	if got.sha256 != record.ArchiveSHA256 || got.bytes != record.ArchiveBytes {
		return fmt.Errorf("build cache %s holds %s (%d bytes), want %s (%d bytes): %w",
			record.Digest, got.sha256, got.bytes, record.ArchiveSHA256, record.ArchiveBytes, ErrCacheRefused)
	}
	if err := expireTestResults(dst); err != nil {
		return fmt.Errorf("expire test results in build cache %s: %w", record.Digest, err)
	}
	return nil
}

func (s *Store) Prune(repositoryID int64, keep int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := openRealDir(s.dir)
	if err != nil {
		return fmt.Errorf("open build cache directory: %w", err)
	}
	defer root.Close() //nolint:errcheck // nothing is written through it after this
	records, err := s.list(root, repositoryID)
	if err != nil {
		return err
	}
	var failed error
	for i, record := range records {
		if i < keep {
			continue
		}
		name := contentaddr.Hex(string(record.Digest))
		if _, err := cacheFiles(root, name); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		if err := root.Rename(name, removingPrefix+name); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		failed = errors.Join(failed, removeCacheDir(root, removingPrefix+name))
	}
	if failed != nil {
		return fmt.Errorf("prune build caches: %w", failed)
	}
	return nil
}

func removeCacheDir(root *os.Root, name string) error {
	held, err := cacheFiles(root, name)
	if err != nil {
		return err
	}
	for _, file := range held {
		if err := root.Remove(filepath.Join(name, file)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return root.Remove(name)
}

func cacheFiles(root *os.Root, name string) ([]string, error) {
	listed, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !listed.IsDir() {
		return nil, fmt.Errorf("%s is not a directory (mode %s): %w", name, listed.Mode().Type(), ErrCacheRefused)
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	held, err := sortedNames(dir)
	if err := errors.Join(err, dir.Close()); err != nil {
		return nil, err
	}
	for _, file := range held {
		if file != recordName && file != archiveName && file != finderName {
			return nil, fmt.Errorf("%s holds %s, which no cache does: %w", name, file, ErrCacheRefused)
		}
	}
	return held, nil
}

func readRecord(root *os.Root, name string) (Record, error) {
	digest, ok := contentaddr.FromHex(name)
	if !ok {
		return Record{}, fmt.Errorf("directory name %q: %w", name, ErrInvalidRecord)
	}
	file, err := openFile(root, name, recordName)
	if err != nil {
		return Record{}, err
	}
	defer file.Close() //nolint:errcheck // read-only handle
	body, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return Record{}, err
	}
	if len(body) > maxRecordBytes {
		return Record{}, fmt.Errorf("%w: %w", ErrInvalidRecord, strictjson.ErrLimitExceeded)
	}
	return decodeRecord(body, domain.Digest(digest))
}

func openFile(root *os.Root, name, file string) (*os.File, error) {
	dir, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	at := filepath.Join(name, file)
	listed, err := root.Lstat(at)
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() || !listed.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file in a real directory: %w", at, ErrCacheRefused)
	}
	opened, err := root.Open(at)
	if err != nil {
		return nil, err
	}
	info, err := opened.Stat()
	if err == nil && !os.SameFile(listed, info) {
		err = fmt.Errorf("%s changed while it was opened: %w", at, ErrCacheRefused)
	}
	if err != nil {
		_ = opened.Close()
		return nil, err
	}
	return opened, nil
}
