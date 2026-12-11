package ward

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const scratchPrefix = "freeside-"

func validScratchParent(p string) error {
	switch {
	case p == "":
		return errors.New("is unset")
	case !filepath.IsAbs(p):
		return fmt.Errorf("%q is not absolute", p)
	case filepath.Clean(p) != p:
		return fmt.Errorf("%q is not clean", p)
	case p == string(filepath.Separator):
		return fmt.Errorf("%q is the filesystem root", p)
	default:
		return nil
	}
}

func PrepareScratchParent(parent string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if err := validScratchParent(parent); err != nil {
		return fmt.Errorf("ward scratch parent: %w", err)
	}
	if info, err := os.Lstat(parent); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("ward scratch parent %q is not a directory (mode %s)", parent, info.Mode().Type())
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect ward scratch parent: %w", err)
	} else if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create ward scratch parent: %w", err)
	} else {
		info, err := os.Lstat(parent)
		if err != nil {
			return fmt.Errorf("inspect ward scratch parent: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("ward scratch parent %q is not a directory (mode %s)", parent, info.Mode().Type())
		}
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		return fmt.Errorf("open ward scratch parent %q: %w", parent, err)
	}
	defer func() { _ = root.Close() }()

	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open ward scratch parent %q: %w", parent, err)
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil {
		return fmt.Errorf("list ward scratch parent %q: %w", parent, readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close ward scratch parent %q: %w", parent, closeErr)
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, scratchPrefix) {
			continue
		}
		entryPath := filepath.Join(parent, name)
		childInfo, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("inspect %s: %w", entryPath, err))
			continue
		}
		isDir := childInfo.IsDir()
		if !isDir && !childInfo.Mode().IsRegular() {
			logger.Warn("kept non-scratch entry in ward scratch parent", "path", entryPath, "mode", childInfo.Mode().String())
			continue
		}
		if err := removeScratchEntry(root, name, isDir); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", entryPath, err))
			continue
		}
		logger.Info("removed leftover ward scratch", "path", entryPath)
	}
	if len(errs) > 0 {
		logger.Warn("sweep leftover ward scratch", "parent", parent, "error", errors.Join(errs...))
	}
	return nil
}

func removeScratchEntry(root *os.Root, name string, isDir bool) error {
	if err := root.RemoveAll(name); err == nil {
		return nil
	} else if !isDir {
		return err
	}
	_ = fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = root.Chmod(filepath.FromSlash(p), 0o700)
		}
		return nil
	})
	return root.RemoveAll(name)
}
