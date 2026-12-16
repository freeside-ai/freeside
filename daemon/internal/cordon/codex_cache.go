package cordon

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

var homebrewDownloadsPath = []string{"Library", "Caches", "Homebrew", "downloads"}

const (
	codexPackageMarker     = "--codex-package-"
	codexPackageSuffix     = ".tar.gz"
	codexPackageExecutable = "bin/codex"
	tarBlock               = 512
	tarEndOfArchive        = 2 * tarBlock
)

type codexCacheLimits struct {
	listed, candidates, entries int
	archive, expanded           int64
	executable                  int64
	elapsed                     time.Duration
}

func defaultCodexCacheLimits() codexCacheLimits {
	return codexCacheLimits{
		listed: 10000, candidates: 8, entries: 4096,
		archive: 1 << 30, expanded: 4 << 30, executable: maxCLISize,
		elapsed: 5 * time.Minute,
	}
}

func (c Config) retainCodexFromCache(ctx context.Context, limits codexCacheLimits) error {
	ctx, cancel := context.WithTimeout(ctx, limits.elapsed)
	defer cancel()
	dir, err := openDownloads(c.codexCacheHome)
	if err != nil {
		return fmt.Errorf("read Homebrew's download cache: %w", err)
	}
	defer func() { _ = dir.Close() }()
	candidates, untried, err := codexDownloads(dir, limits)
	if err != nil {
		return fmt.Errorf("list Homebrew's download cache %s: %w", dir.Name(), err)
	}
	if len(candidates) == 0 {
		return fmt.Errorf("the Homebrew download cache %s holds no Codex package", dir.Name())
	}
	var errs []error
	for _, name := range candidates {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		err := c.retainCodexFromPackage(ctx, dir, name, limits)
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Errorf("cached package %s: %w", name, err))
	}
	if untried > 0 {
		errs = append(errs, fmt.Errorf("%d older cached Codex packages went untried; only the newest %d are read",
			untried, limits.candidates))
	}
	return errors.Join(errs...)
}

func openDownloads(home string) (*os.File, error) {
	fd, err := unix.Open(home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: home, Err: err}
	}
	at := home
	for _, name := range homebrewDownloadsPath {
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		at = filepath.Join(at, name)
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: at, Err: err}
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), at), nil
}

func codexDownloads(dir *os.File, limits codexCacheLimits) ([]string, int, error) {
	type download struct {
		name     string
		modified time.Time
	}
	var found []download
	listed := 0
	for {
		batch, err := dir.ReadDir(256)
		listed += len(batch)
		if listed > limits.listed {
			return nil, 0, fmt.Errorf("it holds more than %d entries", limits.listed)
		}
		for _, entry := range batch {
			name := entry.Name()
			if !entry.Type().IsRegular() || !strings.Contains(name, codexPackageMarker) || !strings.HasSuffix(name, codexPackageSuffix) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			found = append(found, download{name: name, modified: info.ModTime()})
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, err
		}
	}
	slices.SortFunc(found, func(a, b download) int {
		return cmp.Or(b.modified.Compare(a.modified), strings.Compare(a.name, b.name))
	})
	tried := min(len(found), limits.candidates)
	names := make([]string, 0, tried)
	for _, d := range found[:tried] {
		names = append(names, d.name)
	}
	return names, len(found) - tried, nil
}

func (c Config) retainCodexFromPackage(ctx context.Context, dir *os.File, name string, limits codexCacheLimits) (err error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), filepath.Join(dir.Name(), name))
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("it is not a regular file")
	}
	if info.Size() > limits.archive {
		return fmt.Errorf("it exceeds the package size limit of %d bytes", limits.archive)
	}
	read := &countingReader{ctx: ctx, r: io.LimitReader(f, info.Size()+1)}
	staged, err := c.stageCodexFromPackage(read, limits)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, staged.Abort()) }()
	if read.n != info.Size() {
		return errors.New("it changed size while it was read")
	}
	if err := staged.Chmod(0o500); err != nil {
		return err
	}
	return staged.Commit(c.CodexCLI)
}

func (c Config) stageCodexFromPackage(r io.Reader, limits codexCacheLimits) (staged *atomicfile.Writer, err error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	expanded := &countingReader{r: gz, limit: limits.expanded}
	tr := tar.NewReader(expanded)
	defer func() {
		if err != nil && staged != nil {
			err = errors.Join(err, staged.Abort())
			staged = nil
		}
	}()
	seen := map[string]struct{}{}
	var digest string
	var lastEntryEnd int64
	for entries := 0; ; entries++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return staged, err
		}
		if entries >= limits.entries {
			return staged, fmt.Errorf("it holds more than %d entries", limits.entries)
		}
		lastEntryEnd = expanded.n + (hdr.Size+tarBlock-1)/tarBlock*tarBlock
		name, err := packageEntryName(hdr.Name)
		if err != nil {
			return staged, err
		}
		if _, dup := seen[name]; dup {
			return staged, fmt.Errorf("it names %q twice", name)
		}
		seen[name] = struct{}{}
		switch hdr.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			if name != codexPackageExecutable {
				continue
			}
			if hdr.Size > limits.executable {
				return staged, fmt.Errorf("its %s exceeds the CLI size limit of %d bytes", name, limits.executable)
			}
			staged, digest, err = c.stageCodex(tr, hdr.Size)
			if err != nil {
				return staged, err
			}
		default:
			return staged, fmt.Errorf("its entry %q is not a regular file or directory", name)
		}
	}
	if err := requireZeros(expanded); err != nil {
		return staged, err
	}
	if tail := expanded.n - lastEntryEnd; tail < tarEndOfArchive || expanded.trailingZeros < tail {
		return staged, errors.New("it ends without the archive's end marker")
	}
	if staged == nil {
		return nil, fmt.Errorf("it holds no %s", codexPackageExecutable)
	}
	if digest != c.CodexCLISHA256 {
		return staged, fmt.Errorf("its %s is %s, not the approved Codex digest", codexPackageExecutable, digest)
	}
	return staged, nil
}

func (c Config) stageCodex(r io.Reader, size int64) (*atomicfile.Writer, string, error) {
	dir := filepath.Dir(c.CodexCLI)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	out, err := atomicfile.Create(dir, ".codex-*")
	if err != nil {
		return nil, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(h, out), r)
	if err == nil && n != size {
		err = fmt.Errorf("its %s ended after %d of %d bytes", codexPackageExecutable, n, size)
	}
	if err != nil {
		return out, "", err
	}
	return out, hex.EncodeToString(h.Sum(nil)), nil
}

func requireZeros(r io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if !bytes.Equal(buf[:n], make([]byte, n)) {
			return errors.New("it carries data after the archive's end")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func packageEntryName(name string) (string, error) {
	trimmed := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	if trimmed == "" || trimmed == "." || path.IsAbs(trimmed) || path.Clean(trimmed) != trimmed ||
		trimmed == ".." || strings.HasPrefix(trimmed, "../") || strings.ContainsAny(trimmed, "\\\x00") {
		return "", fmt.Errorf("its entry %q is not a plain relative name", name)
	}
	return trimmed, nil
}

type countingReader struct {
	ctx           context.Context
	r             io.Reader
	limit         int64
	n             int64
	trailingZeros int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.ctx != nil {
		if err := c.ctx.Err(); err != nil {
			return 0, err
		}
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.limit > 0 && c.n > c.limit {
		return n, fmt.Errorf("it expands past %d bytes", c.limit)
	}
	zeros := 0
	for zeros < n && p[n-1-zeros] == 0 {
		zeros++
	}
	if zeros == n {
		c.trailingZeros += int64(n)
	} else {
		c.trailingZeros = int64(zeros)
	}
	return n, err
}
