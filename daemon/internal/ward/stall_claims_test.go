package ward

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestStallWatchConcludesOnALiveContextAfterTheWaitsOwnContextEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		now := start
		cfg := testConfig().withDefaults()
		cfg.StallInterval = time.Minute
		cfg.Now = func() time.Time { return now }
		var mu sync.Mutex
		var calls []bool
		var conclusionErr error
		hs := testHandoffSpec()
		hs.Stall = func(ctx context.Context, stalled bool) error {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, stalled)
			if !stalled {
				conclusionErr = ctx.Err()
			}
			return nil
		}
		waitCtx, endWait := context.WithCancel(context.Background())
		w := newStallWatch(waitCtx, cfg, hs, func() time.Time { return time.Time{} })
		now = start.Add(time.Minute)
		w.poll()
		w.calls.Wait()
		endWait()
		w.finish()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(calls, []bool{true, false}) || conclusionErr != nil {
			t.Fatalf("calls = %v, conclusion ctx err = %v; want raise then a conclusion on a live context", calls, conclusionErr)
		}
	})
}
