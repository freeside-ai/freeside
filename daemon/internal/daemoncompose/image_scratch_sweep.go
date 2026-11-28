package daemoncompose

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
)

type imageScratchTarget struct {
	dir    string
	prefix string
}

var imageScratchTargets = []imageScratchTarget{
	{dir: projectImageRebuildScratchDir, prefix: projectimage.ScratchDirPrefix},
	{dir: imageUpkeepScratchDir, prefix: engine.ImageUpkeepScratchPrefix},
}

// SweepImageScratch removes leftover per-pass project-image rebuild and
// image-upkeep scratch directories left under seedRoot by a crashed daemon.
//
// Before removing any entry, it re-checks three conditions: the entry sits
// inside seedRoot (every stat, list, and delete runs through one os.OpenRoot
// on seedRoot), both the scratch root and the entry are real directories via
// Lstat (never following symlinks), and the entry's name begins with that
// root's per-pass scratch prefix.
//
// A missing seed root or scratch root is skipped without error and is not
// created. Removed directories are logged at info, and a scratch root or
// prefixed entry that is not a real directory is logged at warn and left
// untouched. Inspection, listing, and removal failures do not stop the rest
// of the sweep; they are returned joined with each entry's path for the
// caller to log at warn. In the installed start and the deputy, the
// seed_root check that comes later still refuses a checkout that git reports
// dirty, exactly as it did before this change; after the composition site in
// a flag-composed start, a leftover stays in place.
func SweepImageScratch(seedRoot string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	seed, err := os.OpenRoot(seedRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open seed root %q: %w", seedRoot, err)
	}
	defer func() { _ = seed.Close() }()

	var errs []error
	for _, target := range imageScratchTargets {
		rootPath := filepath.Join(seedRoot, target.dir)
		info, err := seed.Lstat(target.dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("inspect %s: %w", rootPath, err))
			continue
		}
		if !info.IsDir() {
			logger.Warn("kept non-directory image scratch root", "path", rootPath, "mode", info.Mode().String())
			continue
		}
		dir, err := seed.Open(target.dir)
		if err != nil {
			errs = append(errs, fmt.Errorf("open %s: %w", rootPath, err))
			continue
		}
		entries, readErr := dir.ReadDir(-1)
		_ = dir.Close()
		if readErr != nil {
			errs = append(errs, fmt.Errorf("list %s: %w", rootPath, readErr))
			continue
		}

		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasPrefix(name, target.prefix) {
				continue
			}
			relPath := filepath.Join(target.dir, name)
			entryPath := filepath.Join(rootPath, name)
			childInfo, err := seed.Lstat(relPath)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("inspect %s: %w", entryPath, err))
				continue
			}
			if !childInfo.IsDir() {
				logger.Warn("kept non-directory image scratch entry", "path", entryPath, "mode", childInfo.Mode().String())
				continue
			}
			if err := seed.RemoveAll(relPath); err != nil {
				errs = append(errs, fmt.Errorf("remove %s: %w", entryPath, err))
				continue
			}
			logger.Info("removed leftover image scratch", "path", entryPath)
		}
	}
	return errors.Join(errs...)
}
