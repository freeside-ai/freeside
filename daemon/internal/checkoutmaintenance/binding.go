package checkoutmaintenance

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"golang.org/x/sys/unix"
)

func (b Binding) validPaths() bool {
	if !filepath.IsAbs(b.Root) || b.Root == "/" || filepath.Clean(b.Root) != b.Root {
		return false
	}
	for _, name := range []string{b.Clone, b.Tree, b.Admin} {
		if !fs.ValidPath(name) || strings.HasPrefix(name, ".") || strings.Contains(name, "/") {
			return false
		}
	}
	return b.Clone != b.Tree
}

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && (info.IsDir() || info.Mode().IsRegular() && st.Nlink == 1)
}

func (s *session) pinned(path string, id os.FileInfo) bool {
	f, err := s.root.Lstat(path)
	return err == nil && id != nil && f.IsDir() && owned(f) && os.SameFile(f, id)
}

func (s *session) plainEntry(path string) (os.FileInfo, error) {
	info, err := s.root.Lstat(path)
	if err != nil || !owned(info) {
		return nil, denied
	}
	f, err := s.root.Open(path)
	if err != nil {
		return nil, err
	}
	size, err := unix.Flistxattr(int(f.Fd()), nil)
	if closeErr := f.Close(); err != nil || closeErr != nil || size != 0 {
		return nil, denied
	}
	return info, nil
}

func (s *session) check() error {
	p, err := s.Check()
	r := s.Registration.Scope
	if err != nil || p.Registration != s.Registration || p.UID != r.UID || p.Account != r.Name || !p.Exclusive || !p.Unreused || p.Keep {
		return denied
	}
	resolved, err := filepath.EvalSymlinks(s.Root)
	if err != nil || resolved != s.Root {
		return denied
	}
	f, err := os.Lstat(s.Root)
	if err != nil || !s.pinned(".", s.RootID) || !os.SameFile(f, s.RootID) || !s.pinned(s.Clone, s.CloneID) || !s.pinned(s.common, s.CommonID) {
		return denied
	}
	return s.ctx.Err()
}

func (s *session) exists(path string) (bool, error) {
	_, err := s.root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *session) read(path string) (string, error) {
	info, err := s.root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !owned(info) || info.Size() > 1<<20 {
		return "", denied
	}
	data, err := s.root.ReadFile(path)
	return string(data), err
}

func (s *session) matches(path, want string) bool {
	got, err := s.read(path)
	return err == nil && got == want+"\n"
}

func (s *session) validate() (bool, error) {
	if err := s.check(); err != nil {
		return false, err
	}
	err := fs.WalkDir(s.root.FS(), s.common, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil || !owned(info) || strings.HasSuffix(fold(d.Name()), ".lock") {
			return denied
		}
		rel := strings.TrimPrefix(path, s.common+"/")
		switch fold(rel) {
		case "packed-refs", "reftable", "shallow", "info/grafts", "refs/replace", "objects/info/alternates", "objects/info/http-alternates", "config.worktree", "commondir":
			return denied
		}
		switch fold(d.Name()) {
		case "locked", "rebase-merge", "rebase-apply", "sequencer", "bisect_start", "merge_head", "cherry_pick_head", "revert_head":
			return denied
		}
		if strings.HasPrefix(fold(rel), "refs/heads/") && !info.IsDir() {
			v, err := s.read(path)
			if err != nil || len(v) != 41 || v[40] != '\n' || !pathfold.ValidSHA1Hex(v[:40]) {
				return denied
			}
		}
		return s.ctx.Err()
	})
	if err != nil {
		return false, err
	}
	for _, dir := range []string{"refs", "objects"} {
		info, err := s.root.Lstat(s.common + "/" + dir)
		if err != nil || !info.IsDir() {
			return false, denied
		}
	}
	tree, err := s.exists(s.Tree)
	if err != nil {
		return false, err
	}
	admin, err := s.exists(s.admin)
	if err != nil || tree != admin {
		return false, denied
	}
	if tree && (!s.pinned(s.Tree, s.TreeID) || !s.pinned(s.admin, s.AdminID) ||
		!s.matches(s.Tree+"/.git", "gitdir: "+s.Root+"/"+s.admin) ||
		!s.matches(s.admin+"/gitdir", s.Root+"/"+s.Tree+"/.git") ||
		!s.matches(s.admin+"/commondir", "../..")) {
		return false, denied
	}
	return tree, s.heads("")
}

func (s *session) idle(ref string) error {
	if _, err := s.validate(); err != nil {
		return err
	}
	return s.heads(ref)
}

func (s *session) heads(unused string) error {
	dirs := []string{s.common}
	entries, err := fs.ReadDir(s.root.FS(), s.common+"/worktrees")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, d := range entries {
		dir := s.common + "/worktrees/" + d.Name()
		if !d.IsDir() || !s.matches(dir+"/commondir", "../..") {
			return denied
		}
		back, err := s.read(dir + "/gitdir")
		if err != nil || !strings.HasSuffix(back, "/.git\n") || !filepath.IsAbs(back) {
			return denied
		}
		if dir != s.admin && fold(filepath.Clean(strings.TrimSuffix(back, "\n"))) == fold(s.Root+"/"+s.Tree+"/.git") {
			return denied
		}
		dirs = append(dirs, dir)
	}
	for _, dir := range dirs {
		v, err := s.read(dir + "/HEAD")
		if err != nil || !strings.HasSuffix(v, "\n") {
			return denied
		}
		v = strings.TrimSuffix(v, "\n")
		if pathfold.ValidSHA1Hex(v) {
			continue
		}
		ref, ok := strings.CutPrefix(v, "ref: ")
		if !ok || !strings.HasPrefix(ref, "refs/heads/") || !fs.ValidPath(ref) || strings.ContainsFunc(ref, unicode.IsControl) || strings.Contains(ref, " ") || fold(ref) == fold(unused) {
			return denied
		}
	}
	return nil
}

func fold(path string) string { return pathfold.FoldPath(pathfold.NormalizeAliases(path)) }

func (s *session) ref(name string) (domain.MaintenanceRef, error) {
	var zero domain.MaintenanceRef
	dir := s.common
	for part := range strings.SplitSeq(name, "/") {
		entries, err := fs.ReadDir(s.root.FS(), dir)
		if err != nil {
			return zero, err
		}
		var found fs.DirEntry
		for _, d := range entries {
			if d.Name() == part {
				found = d
			} else if fold(d.Name()) == fold(part) {
				return zero, denied
			}
		}
		dir += "/" + part
		if found == nil {
			if exists, err := s.exists(dir); err != nil || exists {
				return zero, denied
			}
			return domain.MaintenanceRef{Absent: true}, nil
		}
		expectDirectory := dir != s.common+"/"+name
		if found.IsDir() != expectDirectory {
			return domain.MaintenanceRef{Absent: true}, nil
		}
	}
	data, err := s.read(dir)
	if err != nil || len(data) != 41 || data[40] != '\n' {
		return zero, denied
	}
	if err = s.local.require(data[:40]); err != nil {
		return zero, err
	}
	return domain.MaintenanceRef{OID: data[:40]}, nil
}

func (s *session) change(ref, old, target string) error {
	if err := s.idle(ref); err != nil {
		return err
	}
	current, err := s.ref(ref)
	if err != nil || current.OID != old {
		return denied
	}
	path := s.common + "/" + ref
	if _, err = s.plainEntry(path); err != nil {
		return err
	}
	lock := path + ".lock"
	f, err := s.root.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = s.root.Remove(lock) }()
	if target != "" {
		_, err = f.WriteString(target + "\n")
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || !s.matches(path, old) {
		return denied
	}
	if target == "" {
		return s.root.Remove(path)
	}
	return s.root.Rename(lock, path)
}
