package importer

import (
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func openRegular(name string, notRegularErr error) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: hardened open of a daemon-supplied handoff path; type is verified below
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%q is not a regular file (mode %s): %w", name, fi.Mode().Type(), notRegularErr)
	}
	return f, nil
}

func openRegularAt(parent *os.File, name string, notRegularErr error) (*os.File, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return nil, fmt.Errorf("invalid child file name %q: %w", name, notRegularErr)
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("wrap child file %q descriptor: %w", name, notRegularErr)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("child %q is not a regular file (mode %s): %w", name, fi.Mode().Type(), notRegularErr)
	}
	return f, nil
}

func openDirectory(name string, notDirectoryErr error) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0) //nolint:gosec // G304: hardened open of a daemon-supplied handoff path; type is verified below
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.IsDir() {
		_ = f.Close()
		return nil, fmt.Errorf("%q is not a directory (mode %s): %w", name, fi.Mode().Type(), notDirectoryErr)
	}
	return f, nil
}

func openDirectoryAt(parent *os.File, name string, notDirectoryErr error) (*os.File, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return nil, fmt.Errorf("invalid child directory name %q: %w", name, notDirectoryErr)
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("wrap child directory %q descriptor: %w", name, notDirectoryErr)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.IsDir() {
		_ = f.Close()
		return nil, fmt.Errorf("child %q is not a directory (mode %s): %w", name, fi.Mode().Type(), notDirectoryErr)
	}
	return f, nil
}
