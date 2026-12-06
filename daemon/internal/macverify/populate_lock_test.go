package macverify

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func requirePopulateLockHeld(t *testing.T, cacheDir string) error {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(cacheDir, ".populate.lock"), os.O_RDWR, 0) //nolint:gosec // G304: the test cache's lock file
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return errors.New("populate ran without holding the cache's lock")
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return err
	}
	return nil
}

func TestPopulateGoCacheHoldsTheCacheLockWhileItRuns(t *testing.T) {
	t.Parallel()
	root, source := goCacheRoot(t), goWorkspace(t)
	fake := &fakeGoTools{}
	tools := fake.tools()
	var lockErr error
	fetch := tools.fetch
	tools.fetch = func(ctx context.Context, url string, w io.Writer) error {
		lockErr = requirePopulateLockHeld(t, goCacheDir(root))
		return fetch(ctx, url, w)
	}
	if _, err := populateGoCache(t.Context(), PopulateOptions{ExecutorRoot: root, Source: source}, tools); err != nil {
		t.Fatalf("populate: %v", err)
	}
	if lockErr != nil {
		t.Fatal(lockErr)
	}
}

func TestPopulateSwiftCacheHoldsTheCacheLockWhileItRuns(t *testing.T) {
	t.Parallel()
	root, source := cacheRoot(t), swiftWorkspace(t)
	fake := &fakePopulateTools{t: t}
	tools := fake.tools()
	var lockErr error
	run := tools.run
	tools.run = func(ctx context.Context, c toolCommand) ([]byte, error) {
		if lockErr == nil {
			lockErr = requirePopulateLockHeld(t, filepath.Join(root, swiftCacheDirName))
		}
		return run(ctx, c)
	}
	if _, err := populateSwiftCache(t.Context(), PopulateOptions{ExecutorRoot: root, Source: source}, tools); err != nil {
		t.Fatalf("populate: %v", err)
	}
	if lockErr != nil {
		t.Fatal(lockErr)
	}
}
