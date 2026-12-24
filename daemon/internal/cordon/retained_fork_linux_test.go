package cordon

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

//nolint:paralleltest // Serial: its forks would inherit files that other tests write without the lock.
func TestRetainSurvivesParallelForks(t *testing.T) {
	body := []byte("#!/bin/sh\nexit 0\n#" + strings.Repeat("x", 256<<10) + "\n")
	source := filepath.Join(t.TempDir(), "cli")
	execfixture.Write(t, source, body, 0o700)
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	state := t.TempDir()
	var stop atomic.Bool
	var forks, ready sync.WaitGroup
	ready.Add(16)
	for range 16 {
		forks.Go(func() {
			ready.Done()
			for !stop.Load() {
				if err := exec.CommandContext(t.Context(), "/bin/true").Run(); err != nil {
					t.Errorf("parallel fork: %v", err)
					return
				}
			}
		})
	}
	defer func() {
		stop.Store(true)
		forks.Wait()
	}()
	ready.Wait()
	for i := range 100 {
		target := retainedToolPath(state, digest, strconv.Itoa(i))
		if err := retain(source, target, digest); err != nil {
			t.Fatalf("copy %d: %v", i, err)
		}
		if err := exec.CommandContext(t.Context(), target).Run(); err != nil { //nolint:gosec // G204: the copy of this test's own script
			t.Fatalf("start copy %d: %v", i, err)
		}
	}
}
