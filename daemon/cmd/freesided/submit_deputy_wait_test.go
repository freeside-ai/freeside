package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
)

func TestWaitForStartingDeputyFailsAtTheBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "freeside.db")
		lock, err := daemonlock.Acquire(db)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Close() }()
		start := time.Now()
		err = waitForStartingDeputy(t.Context(), db, time.Minute, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "the deputy on "+db+" is still starting after 1m0s") ||
			!strings.Contains(err.Error(), `"ready for submissions"`) {
			t.Fatalf("err = %v", err)
		}
		if waited := time.Since(start); waited != time.Minute {
			t.Fatalf("waited %s, want the 1m bound", waited)
		}
	})
}

func TestWaitForStartingDeputyDoesNotWaitWithoutAStartingDeputy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "freeside.db")
		var stderr bytes.Buffer
		start := time.Now()
		if err := waitForStartingDeputy(t.Context(), db, time.Minute, &stderr); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(start); waited != 0 || stderr.Len() != 0 {
			t.Fatalf("waited %s and wrote %q with no starting daemon", waited, stderr.String())
		}
	})
}
