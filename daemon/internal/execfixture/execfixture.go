package execfixture

import (
	"os"
	"syscall"
	"testing"
)

// Write writes body to path with mode, as os.WriteFile does (so the
// umask applies), while no fork can inherit the write descriptor. It
// fails the test on error.
func Write(t *testing.T, path string, body []byte, mode os.FileMode) {
	t.Helper()
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, body, mode)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}
