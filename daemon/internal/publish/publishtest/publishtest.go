package publishtest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

var (
	heldMu sync.Mutex
	held   = map[string]*publish.AuthorityWriterLock{}
)

func HoldAuthority(t testing.TB, stateDir string) *publish.AuthorityWriterLock {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("create App authority state directory: %v", err)
	}
	key, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		t.Fatalf("resolve App authority state directory: %v", err)
	}
	heldMu.Lock()
	defer heldMu.Unlock()
	if lock, ok := held[key]; ok {
		return lock
	}
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatalf("acquire App authority writer lock: %v", err)
	}
	held[key] = lock
	t.Cleanup(func() {
		heldMu.Lock()
		delete(held, key)
		heldMu.Unlock()
		_ = lock.Close()
	})
	return lock
}

func Release(t testing.TB, stateDir string) {
	t.Helper()
	key, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		t.Fatalf("resolve App authority state directory: %v", err)
	}
	heldMu.Lock()
	lock := held[key]
	delete(held, key)
	heldMu.Unlock()
	_ = lock.Close()
}
