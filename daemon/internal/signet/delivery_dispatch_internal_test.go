package signet

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type changeBroadcaster struct {
	mu sync.Mutex
	ch chan struct{}
}

func newChangeBroadcaster() *changeBroadcaster {
	return &changeBroadcaster{ch: make(chan struct{})}
}

func (b *changeBroadcaster) changed() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ch
}

func (b *changeBroadcaster) bump() {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.ch)
	b.ch = make(chan struct{})
}

func TestDeliveryPassesBoundABurstAndKeepTheTicker(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		changes := newChangeBroadcaster()
		var passes atomic.Int64
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDeliveryPasses(ctx, time.Hour, time.Second, changes.changed, func() {
				passes.Add(1)
			})
		}()

		synctest.Wait()
		if got := passes.Load(); got != 1 {
			t.Fatalf("passes at start = %d, want 1", got)
		}

		for range 50 {
			changes.bump()
			synctest.Sleep(2 * time.Millisecond)
		}
		synctest.Sleep(time.Second)
		if got := passes.Load(); got != 2 {
			t.Fatalf("passes after a burst inside one gap = %d, want 2", got)
		}

		synctest.Sleep(5 * time.Second)
		if got := passes.Load(); got != 2 {
			t.Fatalf("passes after 5 quiet seconds = %d, want 2", got)
		}

		synctest.Sleep(time.Until(start.Add(time.Hour)))
		if got := passes.Load(); got != 3 {
			t.Fatalf("passes after the fallback interval = %d, want 3", got)
		}

		cancel()
		<-done
	})
}

func TestDeliveryPassesWakeForACommitDuringAPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		changes := newChangeBroadcaster()
		var passes atomic.Int64
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDeliveryPasses(ctx, time.Hour, time.Second, changes.changed, func() {
				if passes.Add(1) == 1 {
					changes.bump()
				}
			})
		}()

		synctest.Wait()
		if got := passes.Load(); got != 1 {
			t.Fatalf("passes at start = %d, want 1", got)
		}

		synctest.Sleep(time.Second)
		if got := passes.Load(); got != 2 {
			t.Fatalf("passes after a commit during the first pass = %d, want 2", got)
		}

		cancel()
		<-done
	})
}

func TestOwedDeliveriesSkipADeviceThatReceivesNone(t *testing.T) {
	t.Parallel()
	pairedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	created := pairedAt.Add(time.Hour)
	item := domain.AttentionItem{ID: "item-1", Status: domain.StatusOpen, CreatedAt: &created}
	devices := []domain.Device{
		{ID: "device-operator", Status: domain.DeviceActive, PairedAt: pairedAt, Scope: domain.DeviceScopeOperator},
		{ID: "device-submit-only", Status: domain.DeviceActive, PairedAt: pairedAt, Scope: domain.DeviceScopeSubmitOnly},
	}
	preferences := map[domain.DeviceID]domain.DeviceNotificationPreference{}
	for _, device := range devices {
		preferences[device.ID] = domain.DeviceNotificationPreference{DeviceID: device.ID, Enabled: true, UpdatedAt: pairedAt}
	}

	owed := owedDeliveries([]domain.AttentionItem{item}, devices, preferences, nil, created)

	want := []owedDelivery{{itemID: "item-1", deviceID: "device-operator"}}
	if !slices.Equal(owed, want) {
		t.Fatalf("owed = %+v, want %+v", owed, want)
	}
}
