package cordon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

const WriterInputFilesDir = export.EvidenceWorkspaceDir + "/input-files"

func WriterInputPath(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if namesAny(antigravityInstructionNames, withoutInertSuffixes(part)) {
			parts[i] = part + inertSuffix
		}
	}
	return WriterInputFilesDir + "/" + strings.Join(parts, "/")
}

const inertSuffix = ".txt"

func withoutInertSuffixes(name string) string {
	for len(name) > len(inertSuffix) && strings.EqualFold(name[len(name)-len(inertSuffix):], inertSuffix) {
		name = name[:len(name)-len(inertSuffix)]
	}
	return name
}

const (
	writerScopeVersion  = "freeside.cordon.writer-scope/v1"
	maxWriterScopeBytes = 8 << 20
)

var ErrWriterConfiguration = errors.New("cordon: the writer's worktree holds agent configuration or replaced a file withheld from it")

type writerScope struct {
	Version   string   `json:"version"`
	RunID     string   `json:"run_id"`
	Withheld  []string `json:"withheld"`
	Absent    []string `json:"absent"`
	Protected []string `json:"protected"`
}

func writeWriterScope(l layout, runID string, configured writerConfiguration, protected []string) error {
	return writeRecordUpTo(l.writerScope, writerScope{
		Version: writerScopeVersion, RunID: runID,
		Withheld: append([]string{}, configured.withheld...), Absent: append([]string{}, configured.absent...),
		Protected: append([]string{}, protected...),
	}, maxWriterScopeBytes)
}

func readWriterScope(l layout, runID string) (writerScope, error) {
	var scope writerScope
	if err := readRecordUpTo(l.writerScope, &scope, maxWriterScopeBytes); err != nil {
		return writerScope{}, fmt.Errorf("cordon: read the writer's scope: %w", err)
	}
	if _, ok := acceptsRecordVersion(writerScopeFormatName, scope.Version); !ok || scope.RunID != runID {
		return writerScope{}, fmt.Errorf("cordon: the writer's scope is not %s's", runID)
	}
	return scope, nil
}

func (s writerScope) refuse(rel string) acp.Reason {
	name := pathfold.NormalizeAliases(filepath.ToSlash(rel))
	parts := strings.Split(name, "/")
	switch {
	case namesAny(antigravityConfigRoots, parts[0]),
		slices.ContainsFunc(parts, func(part string) bool { return namesAny(antigravityInstructionNames, part) }),
		slices.ContainsFunc(slices.Concat(s.Withheld, s.Absent), func(dir string) bool { return foldedWithin(dir, name) }):
		return acp.ReasonConfiguration
	case slices.ContainsFunc(parts, func(part string) bool { return namesAny([]string{".git"}, part) }),
		foldedWithin(WriterInputFilesDir, name),
		pathfold.MatchAny(s.Protected, name, true):
		return acp.ReasonProtectedPath
	}
	return ""
}

func foldedWithin(dir, name string) bool {
	return within(pathfold.FoldPath(name), pathfold.FoldPath(pathfold.NormalizeAliases(dir)))
}

func withholdConfiguration(l layout) (configured writerConfiguration, err error) {
	launch, err := os.OpenRoot(l.dir)
	if err != nil {
		return writerConfiguration{}, fmt.Errorf("cordon: open the launch directory: %w", err)
	}
	defer func() { err = errors.Join(err, launch.Close()) }()
	worktree, err := os.OpenRoot(l.worktree)
	if err != nil {
		return writerConfiguration{}, fmt.Errorf("cordon: open the worktree: %w", err)
	}
	defer func() { err = errors.Join(err, worktree.Close()) }()
	if err := launch.Mkdir(filepath.Base(l.withheld), 0o700); err != nil {
		return writerConfiguration{}, fmt.Errorf("cordon: create the withheld directory: %w", err)
	}
	configured, err = findWriterConfiguration(worktree)
	if err != nil {
		return writerConfiguration{}, err
	}
	from, err := filepath.Rel(l.dir, l.worktree)
	if err != nil {
		return writerConfiguration{}, err
	}
	for _, name := range configured.withheld {
		to := filepath.Join(filepath.Base(l.withheld), name)
		if err := launch.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return writerConfiguration{}, fmt.Errorf("cordon: withhold %q: %w", name, err)
		}
		if err := launch.Rename(filepath.Join(from, name), to); err != nil {
			return writerConfiguration{}, fmt.Errorf("cordon: withhold %q: %w", name, err)
		}
	}
	left, err := repositoryConfiguration(worktree)
	if err != nil {
		return writerConfiguration{}, err
	}
	if len(left) > 0 {
		return writerConfiguration{}, fmt.Errorf("%w: %q is still there", ErrAntigravityCheckout, left[0])
	}
	return configured, nil
}

type withheldView struct {
	tree, held fs.FS
	names      []string
	entries    map[string][]fs.DirEntry
}

var _ fs.ReadLinkFS = withheldView{}

func viewWithWithheld(l layout, runID string, worktree *os.Root) (_ fs.FS, closeHeld func() error, err error) {
	scope, err := readWriterScope(l, runID)
	if err != nil {
		return nil, nil, err
	}
	if err := refuseCollisions(worktree, scope); err != nil {
		return nil, nil, err
	}
	held, err := os.OpenRoot(l.withheld)
	if err != nil {
		return nil, nil, fmt.Errorf("cordon: open the withheld directory: %w", err)
	}
	view := withheldView{
		tree: worktree.FS(), held: held.FS(), names: scope.Withheld, entries: map[string][]fs.DirEntry{},
	}
	for _, name := range scope.Withheld {
		info, err := held.Lstat(name)
		if err != nil {
			return nil, nil, errors.Join(fmt.Errorf("cordon: inspect withheld %q: %w", name, err), held.Close())
		}
		dir := path.Dir(name)
		view.entries[dir] = append(view.entries[dir], fs.FileInfoToDirEntry(info))
	}
	return view, held.Close, nil
}

func refuseCollisions(worktree *os.Root, scope writerScope) error {
	governing, err := repositoryConfiguration(worktree)
	if err != nil && !errors.Is(err, ErrAntigravityCheckout) {
		return err
	}
	if err != nil || len(governing) > 0 {
		return fmt.Errorf("%w: it holds agent configuration", ErrWriterConfiguration)
	}
	for _, name := range scope.Absent {
		if _, err := worktree.Lstat(name); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("%w: configuration names %q, and the run made it", ErrWriterConfiguration, name)
		}
	}
	for _, name := range scope.Withheld {
		if _, err := worktree.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %q was withheld and is there", ErrWriterConfiguration, name)
		}
		dir := path.Dir(name)
		if dir == "." {
			continue
		}
		info, err := worktree.Lstat(dir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%w: the directory of withheld %q is gone", ErrWriterConfiguration, name)
		}
		if stored, err := storedPath(worktree, dir); err != nil || stored != dir {
			return fmt.Errorf("%w: the directory of withheld %q changed", ErrWriterConfiguration, name)
		}
	}
	return nil
}

func (v withheldView) route(name string) fs.FS {
	if slices.ContainsFunc(v.names, func(dir string) bool { return within(name, dir) }) {
		return v.held
	}
	return v.tree
}

func (v withheldView) Open(name string) (fs.File, error) {
	f, err := v.route(name).Open(name)
	if err != nil || len(v.entries[name]) == 0 {
		return f, err
	}
	dir, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, errors.Join(fmt.Errorf("cordon: %q is not a readable directory", name), f.Close())
	}
	return &withheldDir{ReadDirFile: dir, extra: v.entries[name]}, nil
}

func (v withheldView) Lstat(name string) (fs.FileInfo, error) { return fs.Lstat(v.route(name), name) }

func (v withheldView) ReadLink(name string) (string, error) { return fs.ReadLink(v.route(name), name) }

type withheldDir struct {
	fs.ReadDirFile
	extra []fs.DirEntry
}

func (d *withheldDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n > 0 && len(d.extra) > 0 {
		count := min(n, len(d.extra))
		given := d.extra[:count]
		d.extra = d.extra[count:]
		return given, nil
	}
	given := d.extra
	d.extra = nil
	entries, err := d.ReadDirFile.ReadDir(n)
	return append(slices.Clone(given), entries...), err
}
