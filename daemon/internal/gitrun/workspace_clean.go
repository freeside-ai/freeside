package gitrun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func OSMetadataName(base string) bool {
	return base == ".DS_Store" || base == "Icon\r" || strings.HasPrefix(base, "._")
}

func CheckCanonicalSeedWorkspaceCleanIn(ctx context.Context, dir string, maxEntries int, scratchParent string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
	defer root.Close() //nolint:errcheck // read-only checkout handle
	if _, err := root.Lstat(".git"); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}

	scratch, err := os.MkdirTemp(scratchParent, "freeside-ward-git-status-")
	if err != nil {
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of empty Git scratch state
	runner, err := New(Options{
		Scratch: scratch,
		ConfigExtra: []string{
			"-c", "safe.directory=" + dir,
			"-c", "core.worktree=" + dir,
			"-c", "core.filemode=true",
			"-c", "core.ignorecase=false",
			"-c", "core.untrackedCache=false",
		},
	})
	if err != nil {
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
	dirtyPath := ""
	dirty := func(path string) error {
		dirtyPath = path
		return errWorkspaceStatusDirty
	}
	indexed := func(record []byte) error {
		tab := bytes.IndexByte(record, '\t')
		if tab < 0 {
			return errWorkspaceStatusMalformed
		}
		fields := bytes.Fields(record[:tab])
		if len(fields) != 3 {
			return errWorkspaceStatusMalformed
		}
		path, err := workspaceStatusPath(record[tab+1:])
		if err != nil {
			return err
		}
		mode, stage := string(fields[0]), string(fields[2])
		if (mode != "100644" && mode != "100755") || stage != "0" {
			return dirty(path)
		}
		return nil
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, indexed, "-C", dir, "ls-files", "-z", "--stage",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}
	tracked := func(record []byte) error {
		if len(record) < 3 || record[1] != ' ' {
			return errWorkspaceStatusMalformed
		}
		path, err := workspaceStatusPath(record[2:])
		if err != nil {
			return err
		}
		if record[0] != 'H' || OSMetadataName(filepath.Base(filepath.FromSlash(path))) {
			return dirty(path)
		}
		return nil
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, tracked, "-C", dir, "ls-files", "-z", "-v", "--cached",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}

	status := func(record []byte) error {
		if len(record) < 4 || record[2] != ' ' {
			return errWorkspaceStatusMalformed
		}
		state := string(record[:2])
		path, err := workspaceStatusPath(record[3:])
		if err != nil {
			return err
		}
		if state == "??" {
			allowed, err := regularOSMetadata(root, path)
			if err != nil {
				return err
			}
			if allowed {
				return nil
			}
		}
		return dirty(path)
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, status, "-C", dir, "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--no-renames", "--ignore-submodules=all",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}

	ignored := func(record []byte) error {
		path, err := workspaceStatusPath(record)
		if err != nil {
			return err
		}
		allowed, err := regularOSMetadata(root, path)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
		return dirty(path)
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, ignored,
		"-C", dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}
	return nil
}

func CheckCanonicalSeedWorkspaceClean(ctx context.Context, dir string, maxEntries int) error {
	return CheckCanonicalSeedWorkspaceCleanIn(ctx, dir, maxEntries, filepath.Clean(os.TempDir()))
}

const maxWorkspaceStatusRecordBytes = 1 << 20

var (
	errWorkspaceStatusDirty     = errors.New("workspace status found dirt")
	errWorkspaceStatusMalformed = errors.New("workspace status is malformed")
	errWorkspaceStatusBudget    = errors.New("workspace status exceeds the entry budget")
)

type nulRecordWriter struct {
	pending    []byte
	records    int
	maxRecords int
	consume    func([]byte) error
	err        error
}

func (w *nulRecordWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		end := bytes.IndexByte(p, 0)
		if end < 0 {
			if len(w.pending)+len(p) > maxWorkspaceStatusRecordBytes {
				w.err = errWorkspaceStatusMalformed
				return written, w.err
			}
			w.pending = append(w.pending, p...)
			return written + len(p), nil
		}
		if len(w.pending)+end > maxWorkspaceStatusRecordBytes {
			w.err = errWorkspaceStatusMalformed
			return written, w.err
		}
		w.pending = append(w.pending, p[:end]...)
		written += end + 1
		p = p[end+1:]
		w.records++
		if w.maxRecords > 0 && w.records > w.maxRecords {
			w.err = errWorkspaceStatusBudget
			return written, w.err
		}
		if err := w.consume(w.pending); err != nil {
			w.err = err
			return written, err
		}
		w.pending = w.pending[:0]
	}
	return written, nil
}

func runWorkspaceStatusRecords(
	ctx context.Context,
	runner *Runner,
	maxRecords int,
	consume func([]byte) error,
	args ...string,
) error {
	w := &nulRecordWriter{maxRecords: maxRecords, consume: consume}
	runErr := runner.RunTo(ctx, nil, w, args...)
	if w.err != nil {
		return w.err
	}
	if runErr != nil || len(w.pending) != 0 {
		return errWorkspaceStatusMalformed
	}
	return nil
}

func workspaceStatusPath(raw []byte) (string, error) {
	path := string(raw)
	if path == "" || !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", errWorkspaceStatusMalformed
	}
	return path, nil
}

func regularOSMetadata(root *os.Root, path string) (bool, error) {
	localPath := filepath.FromSlash(path)
	if !OSMetadataName(filepath.Base(localPath)) {
		return false, nil
	}
	info, err := root.Lstat(localPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, errWorkspaceStatusMalformed
	}
	return info.Mode().IsRegular(), nil
}

func workspaceStatusFailure(err error, dirtyPath string, maxEntries int) error {
	switch {
	case errors.Is(err, errWorkspaceStatusDirty):
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "workspace not clean: %s", printableWorkspacePath(dirtyPath))
	case errors.Is(err, errWorkspaceStatusBudget):
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "seed source exceeds the entry budget of %d", maxEntries)
	default:
		return runnerio.Failf(runnerio.CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
}

func printableWorkspacePath(path string) string {
	unsafe := func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}
	if strings.IndexFunc(path, unsafe) >= 0 || !utf8.ValidString(path) {
		return strconv.QuoteToGraphic(path)
	}
	return path
}
