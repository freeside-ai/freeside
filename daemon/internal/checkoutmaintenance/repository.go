package checkoutmaintenance

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

const (
	maxObjects = 16384
	maxBytes   = 128 << 20
)

var errMissing = errors.New("missing commit")

type repository struct {
	ctx                  context.Context
	dir                  string
	root                 *os.Root
	git                  *gitrun.Runner
	count                int
	expanded, compressed int64
}

func newRepository(ctx context.Context) (*repository, error) {
	dir, err := os.MkdirTemp("", "checkout-maintenance-")
	if err != nil {
		return nil, err
	}
	r := &repository{ctx: ctx, dir: dir}
	defer func() {
		if err != nil {
			r.close()
		}
	}()
	r.root, err = os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"objects", "refs"} {
		if err = r.root.Mkdir(name, 0o700); err != nil {
			return nil, err
		}
	}
	if err = r.root.WriteFile("HEAD", []byte("ref: refs/heads/private\n"), 0o600); err != nil {
		return nil, err
	}
	r.git, err = gitrun.New(gitrun.Options{Scratch: dir, EnvExtra: []string{"GIT_DIR=" + dir, "GIT_NO_LAZY_FETCH=1"}})
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (r *repository) close() {
	if r.root != nil {
		_ = r.root.Close()
	}
	_ = os.RemoveAll(r.dir)
}

type limitedOutput struct{ buf bytes.Buffer }

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > 16<<20-w.buf.Len() {
		return 0, denied
	}
	return w.buf.Write(p)
}

func (r *repository) run(input io.Reader, args ...string) (string, error) {
	var out limitedOutput
	if err := r.git.RunTo(r.ctx, input, &out, args...); err != nil {
		return "", err
	}
	return out.buf.String(), nil
}

func (r *repository) commit(id string) (bool, error) {
	if !pathfold.ValidSHA1Hex(id) {
		return false, denied
	}
	got, err := r.run(strings.NewReader(id+"\n"), "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return false, err
	}
	switch got {
	case "commit\n":
		if _, err := r.run(nil, "fsck", "--connectivity-only", "--no-reflogs", "--no-dangling", "--no-progress", id); err != nil {
			return false, err
		}
		return true, nil
	case id + " missing\n":
		return false, nil
	}
	return false, denied
}

func (r *repository) require(ids ...string) error {
	for _, id := range ids {
		ok, err := r.commit(id)
		if err != nil {
			return err
		}
		if !ok {
			return errMissing
		}
	}
	return nil
}

func (r *repository) verify() error {
	_, err := r.run(nil, "fsck", "--strict", "--full", "--no-reflogs", "--no-dangling", "--no-progress")
	return err
}

func objectPath(id string) string { return "objects/" + id[:2] + "/" + id[2:] }

func (r *repository) put(id string, data []byte) error {
	r.count++
	r.compressed += int64(len(data))
	if r.count > maxObjects || r.compressed > maxBytes {
		return denied
	}
	z, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	n, err := io.Copy(io.Discard, io.LimitReader(z, maxBytes-r.expanded+1))
	r.expanded += n
	if closeErr := z.Close(); err != nil || closeErr != nil || r.expanded > maxBytes {
		return denied
	}
	if err := r.root.MkdirAll("objects/"+id[:2], 0o700); err != nil {
		return err
	}
	return r.root.WriteFile(objectPath(id), data, 0o600)
}

func (s *session) snapshot() error {
	config, err := s.read(s.common + "/config")
	if err != nil {
		return err
	}
	settings, err := s.local.run(strings.NewReader(config), "config", "--no-includes", "--file", "-", "--null", "--list")
	if err != nil {
		return err
	}
	for field := range strings.SplitSeq(settings, "\x00") {
		key, value, _ := strings.Cut(field, "\n")
		switch key {
		case "core.bare":
			if value != "false" {
				return denied
			}
		case "core.repositoryformatversion":
			if value != "0" {
				return denied
			}
		case "core.worktree", "include.path":
			return denied
		}
		if strings.HasPrefix(key, "extensions.") || strings.HasPrefix(key, "includeif.") {
			return denied
		}
	}
	prefix := s.common + "/objects/"
	err = fs.WalkDir(s.root.FS(), s.common+"/objects", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(path, prefix)
		id := strings.Replace(rel, "/", "", 1)
		info, err := d.Info()
		if err != nil || !pathfold.ValidSHA1Hex(id) || path != s.common+"/"+objectPath(id) || info.Size() > maxBytes-s.local.compressed {
			return denied
		}
		data, err := s.root.ReadFile(path)
		if err != nil {
			return err
		}
		return s.local.put(id, data)
	})
	if err != nil {
		return err
	}
	return s.local.verify()
}
