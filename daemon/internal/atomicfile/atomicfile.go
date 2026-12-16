package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type Writer struct {
	dir  string
	file *os.File
	name string
}

func Create(dir, pattern string) (*Writer, error) {
	if dir == "" {
		return nil, errors.New("atomic file directory is empty")
	}
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	return &Writer{dir: filepath.Clean(dir), file: file, name: file.Name()}, nil
}

func (w *Writer) Write(p []byte) (int, error) {
	if w == nil || w.file == nil {
		return 0, fs.ErrClosed
	}
	return w.file.Write(p)
}

func (w *Writer) Chmod(perm fs.FileMode) error {
	if w == nil || w.file == nil {
		return fs.ErrClosed
	}
	return w.file.Chmod(perm)
}

func (w *Writer) Commit(target string) error {
	return w.commit(target, os.Rename, true, SyncDir)
}

func (w *Writer) CommitWithSync(target string, syncDir func(string) error) error {
	if syncDir == nil {
		return errors.New("atomic file directory sync is nil")
	}
	return w.commit(target, os.Rename, true, syncDir)
}

func (w *Writer) CommitWithoutSync(target string) error {
	return w.commit(target, os.Rename, false, skipDirSync)
}

func (w *Writer) commit(
	target string,
	rename func(string, string) error,
	syncFile bool,
	syncDir func(string) error,
) error {
	if w == nil || w.file == nil {
		return fs.ErrClosed
	}
	if filepath.Clean(filepath.Dir(target)) != w.dir {
		return errors.New("atomic file target is outside the staging directory")
	}

	var syncErr error
	if syncFile {
		syncErr = w.file.Sync()
	}
	closeErr := w.file.Close()
	w.file = nil
	if err := errors.Join(syncErr, closeErr); err != nil {
		return err
	}
	if err := rename(w.name, target); err != nil {
		return err
	}
	w.name = ""
	return syncDir(w.dir)
}

func (w *Writer) Abort() error {
	if w == nil {
		return nil
	}
	var closeErr error
	if w.file != nil {
		closeErr = w.file.Close()
		w.file = nil
	}
	var removeErr error
	if w.name != "" {
		removeErr = os.Remove(w.name)
	}
	if errors.Is(removeErr, fs.ErrNotExist) {
		removeErr = nil
	}
	return errors.Join(closeErr, removeErr)
}

func SyncDir(dir string) error {
	file, err := os.Open(dir) //nolint:gosec // callers supply daemon-owned directories
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func skipDirSync(string) error {
	return nil
}

func WriteFile(path string, data []byte, perm fs.FileMode) error {
	return writeFile(path, data, perm, os.Rename)
}

func WriteFileNoReplace(path string, data []byte, perm fs.FileMode) error {
	return writeFile(path, data, perm, RenameNoReplace)
}

func writeFile(
	path string,
	data []byte,
	perm fs.FileMode,
	rename func(string, string) error,
) (err error) {
	dir := filepath.Dir(path)
	w, err := Create(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		err = withCleanup(err, w.Abort())
	}()
	if err := w.Chmod(perm); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	return w.commit(path, rename, true, SyncDir)
}

func withCleanup(operationErr, cleanupErr error) error {
	if cleanupErr == nil {
		return operationErr
	}
	if operationErr == nil {
		return cleanupErr
	}
	operationMessage := operationErr.Error()
	return fmt.Errorf("atomic file operation failed (%s); cleanup: %w", operationMessage, cleanupErr)
}
