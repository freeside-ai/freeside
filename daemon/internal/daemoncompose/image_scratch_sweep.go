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
