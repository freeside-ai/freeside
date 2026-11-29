package ward

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	handoffExportDirPrefix = "freeside-handoff-"
	handoffExportDirMarker = "-out-"
)

// ExportSweepReport summarizes one SweepUnnamedExports pass.
type ExportSweepReport struct {
	Removed []string
	Kept    int
	Failed  int
}

// SweepUnnamedExports removes unnamed handoff export directories directly
// under Config.ExportRoot whose run has a closed journal record (#387). It is
// meant to run once per daemon start after restart recovery has given orphaned
// runs their first adoption attempt. A removed directory is not always crash
// residue: a loss record may name no directory or a missing one, so the
// removed directory may hold a verified export that recovery could not
// complete. A closed record of any outcome that names an existing directory
// keeps it, and the sweep never reclaims it.
//
// Before removing any entry, this Tier A gate re-checks four conditions:
//  1. The entry name matches freeside-handoff-<run>-out-<digits> (splitting at
//     the last "-out-" because a valid run ID may contain "-out-"), with <run>
//     matching runIDPattern.
//  2. Config.ExportRoot is a real directory when inspected with os.Lstat (a
//     symlink is refused; the state directory is trusted against a swap after
//     that), and every entry listing, Lstat check for a real non-symlink
//     directory, and deletion runs through one os.OpenRoot handle on
//     Config.ExportRoot.
//  3. The configured HandoffJournal returns a valid record for <run> (passing
//     Validate with rec.RunID == <run>) whose Outcome is closed (non-nil, and
//     non-empty ExportDir when HandoffCompleted).
//  4. The record's ExportDir base name does not equal the entry's name. The
//     decoded ExportDir is only compared, never opened or removed.
//
// Every unsure case (open, missing, unreadable, or invalid record; named
// export; symlink; regular file; non-matching name) keeps the entry. A missing
// export root returns an empty report without creating it. An uninitialized
// backend or nil journal is refused. Per-entry failures keep that entry,
// continue sweeping the rest, and return joined errors naming only each
// root-relative entry name.
func (b *Backend) SweepUnnamedExports(ctx context.Context) (ExportSweepReport, error) {
	if b == nil || !b.initialized {
		return ExportSweepReport{}, fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if b.cfg.Journal == nil {
		return ExportSweepReport{}, fmt.Errorf("%w: handoff journal is required to sweep exports", ErrInvalidConfig)
	}

	info, err := os.Lstat(b.cfg.ExportRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return ExportSweepReport{}, nil
	}
	if err != nil {
		return ExportSweepReport{}, fmt.Errorf("inspect export root: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ExportSweepReport{}, fmt.Errorf("export root is not a daemon-owned directory")
	}

	root, err := os.OpenRoot(b.cfg.ExportRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return ExportSweepReport{}, nil
	}
	if err != nil {
		return ExportSweepReport{}, fmt.Errorf("open export root: %w", err)
	}
	defer func() { _ = root.Close() }()

	dir, err := root.Open(".")
	if err != nil {
		return ExportSweepReport{}, fmt.Errorf("open export root directory: %w", err)
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil {
		return ExportSweepReport{}, fmt.Errorf("list export root: %w", readErr)
	}
	if closeErr != nil {
		return ExportSweepReport{}, fmt.Errorf("close export root directory: %w", closeErr)
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	var (
		report ExportSweepReport
		errs   []error
	)
	for _, entry := range entries {
		name := entry.Name()
		runID, ok := parseHandoffExportDirName(name)
		if !ok {
			report.Kept++
			continue
		}
		childInfo, lstatErr := root.Lstat(name)
		if errors.Is(lstatErr, fs.ErrNotExist) {
			continue
		}
		if lstatErr != nil {
			report.Failed++
			errs = append(errs, fmt.Errorf("inspect export %s: %w", name, lstatErr))
			continue
		}
		if !childInfo.IsDir() || childInfo.Mode()&os.ModeSymlink != 0 {
			report.Kept++
			continue
		}

		rec, getErr := b.cfg.Journal.Get(ctx, runID)
		if errors.Is(getErr, ErrJournalRecordNotFound) {
			report.Kept++
			continue
		}
		if getErr != nil {
			report.Failed++
			errs = append(errs, fmt.Errorf("read handoff journal for %s: %w", name, getErr))
			continue
		}
		if verr := rec.Validate(); verr != nil {
			report.Failed++
			errs = append(errs, fmt.Errorf("validate handoff journal for %s: %w", name, verr))
			continue
		}
		if rec.RunID != runID {
			report.Failed++
			errs = append(errs, fmt.Errorf(
				"%w: handoff journal for %s returned record for run %q",
				ErrInvalidJournalRecord, name, rec.RunID,
			))
			continue
		}
		if rec.Outcome == nil {
			report.Kept++
			continue
		}
		if *rec.Outcome == HandoffCompleted && rec.ExportDir == "" {
			report.Failed++
			errs = append(errs, fmt.Errorf(
				"%w: completed handoff journal for %s lacks export location",
				ErrInvalidJournalRecord, name,
			))
			continue
		}
		// Compare base names, never full paths, so a named export stays
		// protected if the state directory moved or is spelled differently.
		// The decoded ExportDir is never opened or removed.
		if filepath.Base(rec.ExportDir) == name {
			report.Kept++
			continue
		}

		// Name the root-relative entry on failure, never a joined path,
		// because ExportRoot is a mutable pathname while root is fd-pinned.
		if rmErr := root.RemoveAll(name); rmErr != nil {
			report.Failed++
			errs = append(errs, fmt.Errorf("remove unnamed export %s: %w", name, rmErr))
			continue
		}
		report.Removed = append(report.Removed, name)
	}

	if b.cfg.Logger != nil {
		b.cfg.Logger.Info(
			"swept unnamed ward exports",
			"removed_count", len(report.Removed),
			"removed", report.Removed,
			"kept", report.Kept,
			"failed", report.Failed,
		)
	}
	return report, errors.Join(errs...)
}

// parseHandoffExportDirName extracts the run ID from a ward handoff export
// directory name ("freeside-handoff-<run>-out-<digits>"). Splitting at the
// last "-out-" preserves run IDs that themselves contain "-out-".
func parseHandoffExportDirName(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, handoffExportDirPrefix)
	if !ok {
		return "", false
	}
	idx := strings.LastIndex(rest, handoffExportDirMarker)
	if idx <= 0 {
		return "", false
	}
	runID := rest[:idx]
	suffix := rest[idx+len(handoffExportDirMarker):]
	if len(suffix) == 0 {
		return "", false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return "", false
		}
	}
	if !runIDPattern.MatchString(runID) {
		return "", false
	}
	return runID, true
}
