package cordon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

const (
	retainedToolsDir     = "cordon-tools"
	openWriterBlocksExec = runtime.GOOS == "linux"
)

func retainedToolPath(state, digest, name string) string {
	return filepath.Join(state, retainedToolsDir, digest, name)
}

func checkRetained(path, digest string) error {
	return inspectRetained(path, digest, true)
}

func inspectRetained(path, digest string, repairMode bool) error {
	if err := retainedDirsAreReal(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: the daemon's retained copy under its own state directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxCLISize {
		return fmt.Errorf("%q exceeds the CLI size limit of %d bytes", path, maxCLISize)
	}
	got, err := copyAndHash(f, info.Size(), io.Discard)
	if err != nil {
		return err
	}
	if got != digest {
		return fmt.Errorf("%s is %s, not the pinned %s", path, got, digest)
	}
	if info.Mode().Perm() == 0o500 {
		return nil
	}
	if !repairMode {
		return fmt.Errorf("%s must have mode 0500", path)
	}
	return f.Chmod(0o500)
}

func retainedDirsAreReal(path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		if filepath.Base(dir) == retainedToolsDir {
			return nil
		}
		if dir == filepath.Dir(dir) {
			return fmt.Errorf("%s is not under %s", path, retainedToolsDir)
		}
	}
}

var retainedRepairs sync.Mutex

func keepRetained(check func() error, sources func() []string, retainFrom func(source string) error) error {
	err := check()
	if err == nil {
		return nil
	}
	retainedRepairs.Lock()
	defer retainedRepairs.Unlock()
	if check() == nil {
		return nil
	}
	var errs []error
	for _, source := range sources() {
		repairErr := retainFrom(source)
		if repairErr == nil {
			return nil
		}
		errs = append(errs, repairErr)
	}
	return errors.Join(append([]error{err}, errs...)...)
}

func retain(source, target, digest string) (err error) {
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: only bytes matching the configured digest can be installed
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not a regular executable", source)
	}
	if info.Size() > maxCLISize {
		return fmt.Errorf("%q exceeds the CLI size limit of %d bytes", source, maxCLISize)
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := retainedDirsAreReal(target); err != nil {
		return err
	}
	if openWriterBlocksExec {
		syscall.ForkLock.RLock()
		defer syscall.ForkLock.RUnlock()
	}
	out, err := atomicfile.Create(dir, "."+filepath.Base(target)+"-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Abort()) }()
	got, err := copyAndHash(in, info.Size(), out)
	if err != nil {
		return err
	}
	if got != digest {
		return fmt.Errorf("%s does not match the approved digest %s", source, digest)
	}
	if err := out.Chmod(0o500); err != nil {
		return err
	}
	return out.Commit(target)
}
