package buildcache

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	// GoBuildDir and LintDir are the two directories a cache holds, under
	// the directory a room mounts: the room's GOCACHE and
	// GOLANGCI_LINT_CACHE.
	GoBuildDir = "go-build"
	LintDir    = "golangci-lint"

	// testExpiry is the file in a Go build cache that names the time, in
	// nanoseconds since 1970, before which no test result is reused.
	testExpiry = GoBuildDir + "/testexpire.txt"

	// fuzzCorpus is the directory of a Go build cache that keeps the inputs
	// fuzzing found, which a later fuzz run starts from.
	fuzzCorpus = GoBuildDir + "/fuzz"

	copyBuffer = 1 << 20

	// maxDepth bounds an entry's path components. Go's deepest entry has
	// four (go-build/00/<hash>-d/<binary>). Unpacking resolves every path
	// from the top, so unbounded depth would let a small archive cost hours.
	maxDepth = 8
)

// testLogMagic and coverMagic start a test's input list and its coverage
// profile in a Go build cache.
var (
	testLogMagic = []byte("# test log\n")
	coverMagic   = []byte("mode: ")
)

var cacheDirs = []string{GoBuildDir, LintDir}

// limits bounds one archive. They are far above a measured cache and exist
// so a build room can't fill the host's disk through the store.
type limits struct {
	bytes   int64
	entries int
}

var defaultLimits = limits{bytes: 8 << 30, entries: 1 << 18}

var (
	// ErrEmptyCache marks a build room that left no Go build cache, as the
	// recipe of a repository with no Go commands does.
	ErrEmptyCache = errors.New("build room left no Go build cache")
	// ErrCacheRefused marks a build room's directory or an archive that
	// holds something a cache never does, or more than one may.
	ErrCacheRefused = errors.New("build cache refused")
)

// sealed is what writeArchive wrote.
type sealed struct {
	sha256 domain.Digest
	bytes  int64
}

// writeArchive writes the cache directories under dir to w as one
// uncompressed tar. The bytes depend only on the files' paths, contents,
// and execute bits: entries are sorted and carry no time, owner, or other
// mode.
//
// dir is a directory a room could write, so every entry is opened through a
// root confined to it, with no link followed, and the opened file must be
// the one listed.
func writeArchive(ctx context.Context, dir string, w io.Writer, max limits) (sealed, error) {
	root, err := openRealDir(dir)
	if err != nil {
		return sealed{}, err
	}
	defer root.Close() //nolint:errcheck // read-only handle
	hash := sha256.New()
	buffered := bufio.NewWriterSize(io.MultiWriter(w, hash), copyBuffer)
	counted := &countingWriter{w: buffered}
	s := &sealer{
		ctx: ctx, tar: tar.NewWriter(counted), counted: counted, max: max,
		buffer: make([]byte, copyBuffer),
	}
	for _, name := range cacheDirs {
		if err := s.dir(root, name, name); err != nil {
			return sealed{}, err
		}
	}
	if !s.built {
		return sealed{}, ErrEmptyCache
	}
	if err := s.tar.Close(); err != nil {
		return sealed{}, err
	}
	// The padding and the trailer count too, as they do for a reader.
	if counted.n > max.bytes {
		return sealed{}, overBytes(max)
	}
	if err := buffered.Flush(); err != nil {
		return sealed{}, err
	}
	return sealed{sha256: domain.Digest(contentaddr.Format(hash.Sum(nil))), bytes: counted.n}, nil
}

type sealer struct {
	ctx     context.Context
	tar     *tar.Writer
	counted *countingWriter
	max     limits
	entries int
	// built is true once a file of the Go build cache was written.
	built  bool
	buffer []byte
}

// dir writes the directory name of parent, whose archive path is at, and
// everything under it. Only a cache directory itself may be absent.
func (s *sealer) dir(parent *os.Root, name, at string) error {
	listed, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) && name == at {
		return nil
	}
	if err != nil {
		return err
	}
	if !listed.IsDir() {
		return fmt.Errorf("%s is not a directory (mode %s): %w", at, listed.Mode().Type(), ErrCacheRefused)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // read-only handle
	if opened, err := dir.Lstat("."); err != nil {
		return err
	} else if !os.SameFile(listed, opened) {
		return fmt.Errorf("%s changed while it was read: %w", at, ErrCacheRefused)
	}
	if err := s.header(&tar.Header{Typeflag: tar.TypeDir, Name: at + "/", Mode: 0o755}); err != nil {
		return err
	}
	names, err := sortedNames(dir)
	if err != nil {
		return err
	}
	for _, child := range names {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		childAt := path.Join(at, child)
		// Every unpacked copy gets its own mark, and no copy a past run's
		// fuzz inputs, under any case the host's file system may fold.
		if childAt == testExpiry || strings.EqualFold(childAt, fuzzCorpus) {
			continue
		}
		info, err := dir.Lstat(child)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			err = s.dir(dir, child, childAt)
		case info.Mode().IsRegular():
			err = s.file(dir, child, childAt, info)
		default:
			err = fmt.Errorf("%s is neither a file nor a directory (mode %s): %w",
				childAt, info.Mode().Type(), ErrCacheRefused)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *sealer) file(dir *os.Root, name, at string, listed fs.FileInfo) error {
	// O_NONBLOCK keeps a file swapped for a FIFO from blocking the open.
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck // read-only handle
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(listed, opened) {
		return fmt.Errorf("%s changed while it was read: %w", at, ErrCacheRefused)
	}
	if opened.Size() > s.max.bytes-s.counted.n {
		return overBytes(s.max)
	}
	prefix := make([]byte, min(opened.Size(), int64(len(testLogMagic))))
	if _, err := io.ReadFull(file, prefix); err != nil {
		return err
	}
	if testData(prefix) {
		return nil
	}
	header := &tar.Header{Typeflag: tar.TypeReg, Name: at, Mode: 0o644, Size: opened.Size()}
	if opened.Mode()&0o100 != 0 {
		header.Mode = 0o755
	}
	if err := s.header(header); err != nil {
		return err
	}
	// The header fixes the length: a file that shrank fails the next
	// header's write, and one that grew is cut at it.
	content := io.MultiReader(bytes.NewReader(prefix), io.LimitReader(file, opened.Size()-int64(len(prefix))))
	if _, err := io.CopyBuffer(onlyWriter{s.tar}, content, s.buffer); err != nil {
		return err
	}
	if strings.HasPrefix(at, GoBuildDir+"/") {
		s.built = true
	}
	return nil
}

// testData reports whether a file starts as the two the toolchain reads a
// past test run back from: the list of inputs the run read, without which
// no result is looked up, and its coverage profile. Any name is checked,
// because the host's file system may fold case.
func testData(prefix []byte) bool {
	return bytes.HasPrefix(prefix, testLogMagic) || bytes.HasPrefix(prefix, coverMagic)
}

func overBytes(max limits) error {
	return fmt.Errorf("cache is over %d bytes: %w", max.bytes, ErrCacheRefused)
}

func (s *sealer) header(header *tar.Header) error {
	s.entries++
	if strings.Count(strings.TrimSuffix(header.Name, "/"), "/") >= maxDepth {
		return fmt.Errorf("%s is over %d levels deep: %w", header.Name, maxDepth, ErrCacheRefused)
	}
	if s.entries > s.max.entries {
		return fmt.Errorf("cache has over %d entries: %w", s.max.entries, ErrCacheRefused)
	}
	header.Format = tar.FormatPAX
	if err := s.tar.WriteHeader(header); err != nil {
		return fmt.Errorf("archive %s: %w", header.Name, err)
	}
	if s.counted.n > s.max.bytes {
		return overBytes(s.max)
	}
	return nil
}

// readArchive unpacks r into dir, an empty directory the caller made, and
// reports the length and hash of everything r held. Nothing in dir may be
// used until the caller has compared both with the record: the bytes are
// checked as a whole, after they are written.
func readArchive(ctx context.Context, r io.Reader, dir string, max limits) (sealed, error) {
	root, err := openRealDir(dir)
	if err != nil {
		return sealed{}, err
	}
	defer root.Close() //nolint:errcheck // every file is closed before this
	hash := sha256.New()
	counted := &countingReader{r: io.TeeReader(io.LimitReader(r, max.bytes+1), hash), ctx: ctx}
	buffered := bufio.NewReaderSize(counted, copyBuffer)
	archive := tar.NewReader(buffered)
	buffer := make([]byte, copyBuffer)
	for entries := 0; ; entries++ {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return sealed{}, err
		}
		if entries >= max.entries {
			return sealed{}, fmt.Errorf("archive has over %d entries: %w", max.entries, ErrCacheRefused)
		}
		if err := unpackEntry(root, archive, header, buffer); err != nil {
			return sealed{}, err
		}
	}
	// The tar ends before its file can: what follows is hashed too, so an
	// archive with bytes appended never matches.
	if _, err := io.CopyBuffer(io.Discard, onlyReader{buffered}, buffer); err != nil {
		return sealed{}, err
	}
	if counted.n > max.bytes {
		return sealed{}, overBytes(max)
	}
	return sealed{sha256: domain.Digest(contentaddr.Format(hash.Sum(nil))), bytes: counted.n}, nil
}

func unpackEntry(root *os.Root, archive *tar.Reader, header *tar.Header, buffer []byte) error {
	name := strings.TrimSuffix(header.Name, "/")
	top, _, _ := strings.Cut(name, "/")
	if !filepath.IsLocal(name) || path.Clean(name) != name || !slices.Contains(cacheDirs, top) {
		return fmt.Errorf("archive entry %q is outside the cache directories: %w", header.Name, ErrCacheRefused)
	}
	switch header.Typeflag {
	case tar.TypeDir:
		// Every directory's own entry comes before its contents, so a
		// missing parent is a malformed archive and fails here.
		return root.Mkdir(name, 0o755)
	case tar.TypeReg:
		if name == testExpiry {
			return fmt.Errorf("archive entry %q is the unpacker's own: %w", header.Name, ErrCacheRefused)
		}
		mode := fs.FileMode(0o644)
		if header.Mode&0o100 != 0 {
			mode = 0o755
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = io.CopyBuffer(onlyWriter{file}, archive, buffer)
		return errors.Join(err, file.Close())
	default:
		return fmt.Errorf("archive entry %q is neither a file nor a directory: %w", header.Name, ErrCacheRefused)
	}
}

// expireTestResults marks every test result in the cache unpacked at dir
// expired, so none is reused even by a toolchain that reads one back some
// other way than testData knows. Go reuses a result only when it was stored
// at or after this time. The last instant an int64 holds, rather than now,
// keeps a build room's clock that ran ahead of the host's from leaving one
// newer than the mark.
func expireTestResults(dir string) error {
	root, err := openRealDir(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // the file is closed by WriteFile
	return root.WriteFile(testExpiry, []byte(strconv.FormatInt(math.MaxInt64, 10)+"\n"), 0o644)
}

// openRealDir opens dir confined to itself, refusing a symlink.
func openRealDir(dir string) (*os.Root, error) {
	listed, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !listed.IsDir() {
		return nil, fmt.Errorf("%s is not a directory (mode %s): %w", dir, listed.Mode().Type(), ErrCacheRefused)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Lstat(".")
	if err == nil && !os.SameFile(listed, opened) {
		err = fmt.Errorf("%s changed while it was opened: %w", dir, ErrCacheRefused)
	}
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func sortedNames(dir *os.Root) ([]string, error) {
	opened, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer opened.Close() //nolint:errcheck // read-only handle
	names, err := opened.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// countingReader also ends a read when ctx does, so a canceled unpack stops
// within one buffer.
type countingReader struct {
	ctx context.Context
	r   io.Reader
	n   int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// onlyWriter and onlyReader hide ReadFrom and WriteTo, so io.CopyBuffer
// uses the buffer it was given.
type (
	onlyWriter struct{ io.Writer }
	onlyReader struct{ io.Reader }
)
