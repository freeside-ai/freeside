package codex

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const usageDirPrefix = "freeside-usage-"

var (
	errUsageDirNotPrivate = errors.New("not a private directory owned by this user")
	errUsageDirReplaced   = errors.New("replaced while it was being opened")
	errUsageDirLive       = errors.New("locked by a live read")
)

func prepareUsageParent(parent string) error {
	if err := validUsageParent(parent); err != nil {
		return err
	}
	if _, err := os.Lstat(parent); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	root, err := openUsageParent(parent)
	if err != nil {
		return err
	}
	return root.Close()
}

func validUsageParent(parent string) error {
	if !filepath.IsAbs(parent) || filepath.Clean(parent) != parent {
		return fmt.Errorf("codex usage directory %q is not a clean absolute path", parent)
	}
	return nil
}

func openUsageParent(parent string) (*os.Root, error) {
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, err
	}
	return openPrivateUsageDir(info, func() (*os.Root, error) { return os.OpenRoot(parent) })
}

func openPrivateUsageDir(checked fs.FileInfo, open func() (*os.Root, error)) (*os.Root, error) {
	stat, ok := checked.Sys().(*syscall.Stat_t)
	if !ok || !checked.IsDir() || int(stat.Uid) != os.Geteuid() || checked.Mode().Perm()&0o077 != 0 {
		return nil, errUsageDirNotPrivate
	}
	root, err := open()
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err == nil && !os.SameFile(checked, opened) {
		err = errUsageDirReplaced
	}
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

func lockUsageDir(dir *os.File) error {
	err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errUsageDirLive
	}
	return err
}

func RecoverUsageSnapshots(parent string, logger *slog.Logger) error {
	if err := validUsageParent(parent); err != nil {
		return err
	}
	root, err := openUsageParent(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open codex usage directory %s: %w", parent, err)
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("list codex usage directory %s: %w", parent, err)
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, usageDirPrefix) {
			continue
		}
		path := filepath.Join(parent, name)
		switch err := recoverUsageDir(root, name); {
		case err == nil:
			logger.Info("removed a leftover Codex usage directory", "path", path)
		case errors.Is(err, errUsageDirNotPrivate), errors.Is(err, errUsageDirReplaced), errors.Is(err, errUsageDirLive):
			logger.Warn("kept a Codex usage directory", "path", path, "reason", err)
		default:
			errs = append(errs, fmt.Errorf("recover %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

func recoverUsageDir(parent *os.Root, name string) error {
	info, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	root, err := openPrivateUsageDir(info, func() (*os.Root, error) { return parent.OpenRoot(name) })
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	held, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = held.Close() }()
	if err := lockUsageDir(held); err != nil {
		return err
	}
	if err := emptyUsageDir(root); err != nil {
		return err
	}
	return removeEmptyUsageDir(parent, name, info)
}

func removeEmptyUsageDir(parent *os.Root, name string, checked fs.FileInfo) error {
	now, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(checked, now) {
		return errUsageDirReplaced
	}
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return unix.Unlinkat(int(dir.Fd()), name, unix.AT_REMOVEDIR)
}

func emptyUsageDir(root *os.Root) error {
	if removeSnapshotThenRest(root) == nil {
		return nil
	}
	_ = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, _ error) error {
		if entry != nil && entry.IsDir() {
			_ = root.Chmod(filepath.FromSlash(path), 0o700)
		}
		return nil
	})
	return removeSnapshotThenRest(root)
}

func removeSnapshotThenRest(root *os.Root) error {
	var errs []error
	if err := root.Remove(filepath.Join("home", "auth.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	errs = append(errs, err)
	for _, entry := range entries {
		errs = append(errs, root.RemoveAll(entry.Name()))
	}
	return errors.Join(errs...)
}
