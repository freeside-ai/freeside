package publishtest_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/publish/publishtest"
)

const publishtestPath = "github.com/freeside-ai/freeside/daemon/internal/publish/publishtest"

func TestPublishtestIsImportedOnlyByTests(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || name == "vendor" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			if imported, _ := strconv.Unquote(spec.Path.Value); imported == publishtestPath {
				t.Errorf("production file %s imports publishtest", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHoldAuthorityCreatesAnOwnerOnlyDirectoryAndSharesOneLock(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "state")
	t.Run("holder", func(t *testing.T) {
		first := publishtest.HoldAuthority(t, stateDir)
		info, err := os.Stat(stateDir)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("state directory = %v, %v; want mode 0700", info, err)
		}
		if second := publishtest.HoldAuthority(t, stateDir); second != first {
			t.Fatal("a second HoldAuthority on one directory returned another lock")
		}
	})
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatalf("the lock outlived the test that took it: %v", err)
	}
	_ = lock.Close()
}

func TestReleaseFreesTheHeldLock(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "state")
	publishtest.HoldAuthority(t, stateDir)
	publishtest.Release(t, stateDir)
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatalf("acquire after Release: %v", err)
	}
	_ = lock.Close()
}
