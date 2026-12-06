package export

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
)

const readDirBatch = 512

func walkWorkspace(fsys fs.FS, opts Options) ([]Entry, error) {
	w := &walker{fsys: fsys, opts: opts}
	if err := w.walkDir("."); err != nil {
		return nil, err
	}
	sort.Slice(w.entries, func(i, j int) bool {
		return string(w.entries[i].sortKey()) < string(w.entries[j].sortKey())
	})
	return w.entries, nil
}

type walker struct {
	fsys    fs.FS
	opts    Options
	seen    int
	entries []Entry
}

func (w *walker) walkDir(dir string) error {
	f, err := w.fsys.Open(dir)
	if err != nil {
		return fmt.Errorf("open directory %q: %w", dir, err)
	}
	rd, ok := f.(fs.ReadDirFile)
	if !ok {
		_ = f.Close()
		return fmt.Errorf("directory %q does not support incremental reads", dir)
	}
	var subdirs []string
	for {
		batch, err := rd.ReadDir(readDirBatch)
		for _, de := range batch {
			descend, walkErr := w.visit(dir, de)
			if walkErr != nil {
				_ = f.Close()
				return walkErr
			}
			if descend != "" {
				subdirs = append(subdirs, descend)
			}
		}
		if errors.Is(err, io.EOF) || (err == nil && len(batch) == 0) {
			break
		}
		if err != nil {
			_ = f.Close()
			return fmt.Errorf("read directory %q: %w", dir, err)
		}
	}
	_ = f.Close()
	for _, sd := range subdirs {
		if err := w.walkDir(sd); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) visit(dir string, de fs.DirEntry) (string, error) {
	w.seen++
	if w.opts.MaxEntries > 0 && w.seen > w.opts.MaxEntries {
		return "", fmt.Errorf("at %q, cap %d: %w", path.Join(dir, de.Name()), w.opts.MaxEntries, ErrTooManyEntries)
	}
	p := path.Join(dir, de.Name())
	if !validCanonicalPath(p) {
		w.entries = append(w.entries, Entry{PathHex: hex.EncodeToString([]byte(p)), Kind: EntryInvalidPath})
		return "", nil
	}
	if p == ".git" {
		w.entries = append(w.entries, Entry{Path: ".git", Kind: EntryGitDir})
		return "", nil
	}
	if p == EvidenceWorkspaceDir {
		return "", nil
	}
	if IsCommitPlanNamespacePath(p) {
		if p != CommitPlanFilename {
			return "", fmt.Errorf("reserved commit-plan path %q: %w", p, ErrCommitPlanPathAlias)
		}
		return "", nil
	}
	info, err := de.Info()
	if err != nil {
		return "", fmt.Errorf("lstat %q: %w", p, err)
	}
	if info.Mode().IsDir() {
		isSub, err := isSubmodule(w.fsys, p)
		if err != nil {
			return "", err
		}
		if isSub {
			w.entries = append(w.entries, Entry{Path: p, Kind: EntrySubmodule})
			return "", nil
		}
		return p, nil
	}
	entry, err := classifyFile(w.fsys, p, info)
	if err != nil {
		return "", err
	}
	if entry.Kind == EntryRegular {
		if err := w.opts.checkLinks(p, info); err != nil {
			return "", err
		}
	}
	w.entries = append(w.entries, entry)
	return "", nil
}

func isSubmodule(fsys fs.FS, dir string) (bool, error) {
	if _, err := fs.Lstat(fsys, path.Join(dir, ".git")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("probe %q: %w", path.Join(dir, ".git"), err)
	}
	return true, nil
}

func classifyFile(fsys fs.FS, p string, info fs.FileInfo) (Entry, error) {
	mode := info.Mode()
	switch {
	case mode&fs.ModeSymlink != 0:
		target, err := fs.ReadLink(fsys, p)
		if err != nil {
			return Entry{}, fmt.Errorf("readlink %q: %w", p, err)
		}
		return Entry{Path: p, Kind: EntrySymlink, Target: &target}, nil
	case mode.IsRegular():
		if mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			return Entry{Path: p, Kind: EntryUnusualMode, Mode: ptrTo(unusualModeString(mode))}, nil
		}
		normalized := "0644"
		if mode.Perm()&0o100 != 0 {
			normalized = "0755"
		}
		size := info.Size()
		return Entry{Path: p, Kind: EntryRegular, Mode: &normalized, Size: &size}, nil
	default:
		return Entry{Path: p, Kind: EntrySpecial}, nil
	}
}

func unusualModeString(mode fs.FileMode) string {
	v := uint32(mode.Perm())
	if mode&fs.ModeSetuid != 0 {
		v |= 0o4000
	}
	if mode&fs.ModeSetgid != 0 {
		v |= 0o2000
	}
	if mode&fs.ModeSticky != 0 {
		v |= 0o1000
	}
	return fmt.Sprintf("%05o", v)
}

func ptrTo[T any](v T) *T { return &v }
