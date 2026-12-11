//go:build linux

package liveread

import (
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/unix"
)

const readChunkBytes = 32 * 1024

func Read(w io.Writer, filePath string, offset int64, limit int) error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("disable dumpable: %w", err)
	}
	if err := validateArgs(filePath, offset, limit); err != nil {
		return err
	}
	how := &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	}
	fd, err := openat2NoIntr(unix.AT_FDCWD, filePath, how)
	if err != nil {
		switch {
		case errors.Is(err, unix.ENOENT):
			return nil
		case errors.Is(err, unix.ELOOP):
			return fmt.Errorf("%w: %w", ErrSymlink, err)
		default:
			return fmt.Errorf("open: %w", err)
		}
	}
	defer func() { _ = unix.Close(fd) }()

	var st unix.Stat_t
	if err := fstatNoIntr(fd, &st); err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return ErrNotRegular
	}

	buf := make([]byte, min(limit, readChunkBytes))
	pos := offset
	remaining := limit
	for remaining > 0 {
		chunk := buf[:min(len(buf), remaining)]
		n, err := preadNoIntr(fd, chunk, pos)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		if n == 0 {
			return nil
		}
		nw, err := w.Write(chunk[:n])
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
		if nw != n {
			return io.ErrShortWrite
		}
		pos += int64(n)
		remaining -= n
	}
	return nil
}

func openat2NoIntr(dirfd int, filePath string, how *unix.OpenHow) (int, error) {
	for {
		fd, err := unix.Openat2(dirfd, filePath, how)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fd, err
	}
}

func fstatNoIntr(fd int, st *unix.Stat_t) error {
	for {
		err := unix.Fstat(fd, st)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return err
	}
}

func preadNoIntr(fd int, buf []byte, offset int64) (int, error) {
	for {
		n, err := unix.Pread(fd, buf, offset)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return n, err
	}
}
