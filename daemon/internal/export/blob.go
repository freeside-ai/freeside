package export

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type blobWriter struct {
	dir       string
	syncBlobs bool
	written   map[Digest]bool
}

func newBlobWriter(outDir, channelDir string, syncBlobs bool) (*blobWriter, error) {
	dir := filepath.Join(outDir, channelDir, "sha256")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create blob directory: %w", err)
	}
	return &blobWriter{dir: dir, syncBlobs: syncBlobs, written: map[Digest]bool{}}, nil
}

func (w *blobWriter) blobs() int { return len(w.written) }

type blobResult struct {
	digest       Digest
	size         int64
	stored       bool
	bytesWritten int64
}

func (w *blobWriter) digestAndStore(fsys fs.FS, p string, store bool, capture io.Writer) (blobResult, error) {
	f, err := fsys.Open(p)
	if err != nil {
		return blobResult{}, fmt.Errorf("open %q: %w", p, err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	var sink io.Writer = h
	if capture != nil {
		sink = io.MultiWriter(h, capture)
	}
	if !store {
		n, err := io.Copy(sink, f)
		if err != nil {
			return blobResult{}, fmt.Errorf("hash %q: %w", p, err)
		}
		d := Digest(contentaddr.Format(h.Sum(nil)))
		return blobResult{digest: d, size: n, stored: w.written[d]}, nil
	}

	tmp, err := atomicfile.Create(w.dir, ".partial-*")
	if err != nil {
		return blobResult{}, fmt.Errorf("stage blob for %q: %w", p, err)
	}
	defer func() { _ = tmp.Abort() }()
	n, err := io.Copy(io.MultiWriter(sink, tmp), f)
	if err != nil {
		return blobResult{}, fmt.Errorf("write blob for %q: %w", p, err)
	}

	d := Digest(contentaddr.Format(h.Sum(nil)))
	if w.written[d] {
		if err := tmp.Abort(); err != nil {
			return blobResult{}, fmt.Errorf("discard duplicate blob for %q: %w", p, err)
		}
		return blobResult{digest: d, size: n, stored: true}, nil
	}
	final := filepath.Join(w.dir, contentaddr.Hex(string(d)))
	var commitErr error
	if w.syncBlobs {
		commitErr = tmp.Commit(final)
	} else {
		commitErr = tmp.CommitWithoutSync(final)
	}
	if commitErr != nil {
		return blobResult{}, fmt.Errorf("commit blob for %q: %w", p, commitErr)
	}
	w.written[d] = true
	return blobResult{digest: d, size: n, stored: true, bytesWritten: n}, nil
}
