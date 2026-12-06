package execfixture

import (
	"os"
	"syscall"
	"testing"
)

func Write(t *testing.T, path string, body []byte, mode os.FileMode) {
	t.Helper()
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, body, mode)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}
