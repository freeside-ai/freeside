package checkoutmaintenance

import (
	"io/fs"
	"path"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func (s *session) clean(ref, head string) error {
	current, err := s.ref(ref)
	if err != nil || current.OID != head || !s.matches(s.admin+"/HEAD", "ref: "+ref) {
		return denied
	}
	err = fs.WalkDir(s.root.FS(), s.admin, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if _, err = s.plainEntry(name); err != nil || name == s.admin {
			return err
		}
		switch strings.TrimPrefix(name, s.admin+"/") {
		case "logs/HEAD":
			return s.checkReflog(name, head)
		case "gitdir", "commondir", "HEAD", "index":
			if !d.Type().IsRegular() {
				return denied
			}
		case "ORIG_HEAD":
			if !s.matches(name, head) {
				return denied
			}
		case "logs", "refs":
			if !d.IsDir() {
				return denied
			}
		default:
			return denied
		}
		return nil
	})
	if err != nil {
		return err
	}
	idx, err := s.read(s.admin + "/index")
	if err != nil {
		return err
	}
	if err = s.local.root.WriteFile("index", []byte(idx), 0o600); err != nil {
		return err
	}
	if _, err = s.local.run(nil, "diff", "--cached", "--quiet", "--ita-invisible-in-index", "--no-ext-diff", "--no-textconv", head, "--"); err != nil {
		return err
	}
	staged, err := s.local.run(nil, "ls-files", "--stage", "--resolve-undo", "-z")
	if err != nil {
		return err
	}
	tree, err := s.local.run(nil, "ls-tree", "-r", "-z", head)
	if err != nil {
		return err
	}
	files := map[string]string{}
	dirs := map[string]bool{}
	var expected strings.Builder
	for entry := range strings.SplitSeq(strings.TrimSuffix(tree, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		header, name, ok := strings.Cut(entry, "\t")
		mode, id, blob := strings.Cut(header, " blob ")
		if !ok || !blob || !pathfold.ValidSHA1Hex(id) || (mode != "100644" && mode != "100755") || !fs.ValidPath(name) {
			return denied
		}
		expected.WriteString(mode + " " + id + " 0\t" + name + "\x00")
		files[name] = mode + " " + id
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	if staged != expected.String() {
		return denied
	}
	err = fs.WalkDir(s.root.FS(), s.Tree, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := s.plainEntry(name)
		if err != nil || name == s.Tree || name == s.Tree+"/.git" {
			return err
		}
		rel := strings.TrimPrefix(name, s.Tree+"/")
		if fold(d.Name()) == ".git" {
			return denied
		}
		if d.IsDir() && dirs[rel] {
			return nil
		}
		want, tracked := files[rel]
		if !tracked {
			if s.Disposable != nil && s.Disposable(rel) {
				return nil
			}
			return denied
		}
		if !info.Mode().IsRegular() || info.Size() > maxBytes {
			return denied
		}
		mode := "100644"
		if info.Mode()&0o100 != 0 {
			mode = "100755"
		}
		f, err := s.root.Open(name)
		if err != nil {
			return err
		}
		id, err := s.local.run(f, "hash-object", "--no-filters", "--stdin")
		_ = f.Close()
		if err != nil || mode+" "+strings.TrimSuffix(id, "\n") != want {
			return denied
		}
		delete(files, rel)
		return nil
	})
	if err != nil || len(files) != 0 {
		return denied
	}
	present, err := s.validate()
	if err != nil || !present || !s.matches(s.admin+"/HEAD", "ref: "+ref) || !s.matches(s.common+"/"+ref, head) {
		return denied
	}
	return nil
}

func (s *session) checkReflog(name, head string) error {
	log, err := s.read(name)
	if err != nil || !strings.HasSuffix(log, "\n") {
		return denied
	}
	history, err := s.local.run(nil, "rev-list", head)
	if err != nil {
		return err
	}
	merged := map[string]bool{strings.Repeat("0", 40): true}
	for id := range strings.SplitSeq(strings.TrimSuffix(history, "\n"), "\n") {
		merged[id] = true
	}
	for entry := range strings.SplitSeq(strings.TrimSuffix(log, "\n"), "\n") {
		old, rest, ok := strings.Cut(entry, " ")
		next, _, hasActor := strings.Cut(rest, " ")
		if !ok || !hasActor || !merged[old] || !merged[next] {
			return denied
		}
	}
	return nil
}
