package verify

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const ScratchPrefix = "freeside-verify-"

func validScratchParent(p string) error {
	if p == "" {
		return errors.New("is unset")
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%q is not absolute", p)
	}
	if filepath.Clean(p) != p {
		return fmt.Errorf("%q is not clean", p)
	}
	return nil
}

func PrepareScratchParent(parent string) (unremoved []error, err error) {
	if err := validScratchParent(parent); err != nil {
		return nil, fmt.Errorf("verify scratch parent: %w", err)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("create verify scratch parent: %w", err)
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, fmt.Errorf("inspect verify scratch parent: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("verify scratch parent %q is not a directory (mode %s)", parent, info.Mode().Type())
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, fmt.Errorf("list verify scratch parent: %w", err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ScratchPrefix) {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		if err := RemoveScratch(path); err != nil {
			unremoved = append(unremoved, fmt.Errorf("remove stale verify scratch %q: %w", path, err))
		}
	}
	return unremoved, nil
}

func RemoveScratch(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:gosec // G302: private scratch being removed
		}
		return nil
	})
	return os.RemoveAll(path)
}
