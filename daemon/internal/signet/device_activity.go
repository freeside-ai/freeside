package signet

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const deviceActivityGranularity = 5 * time.Minute

type deviceActivityThrottle struct {
	mu       sync.Mutex
	lastSeen map[domain.DeviceID]time.Time
}

func (t *deviceActivityThrottle) reserve(id domain.DeviceID, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if last, ok := t.lastSeen[id]; ok && now.Sub(last) < deviceActivityGranularity {
		return false
	}
	if t.lastSeen == nil {
		t.lastSeen = make(map[domain.DeviceID]time.Time)
	}
	t.lastSeen[id] = now
	return true
}

func (t *deviceActivityThrottle) release(id domain.DeviceID, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if last, ok := t.lastSeen[id]; ok && last.Equal(at) {
		delete(t.lastSeen, id)
	}
}

func (s *Service) recordDeviceActivity(ctx context.Context, id domain.DeviceID) {
	now := s.now().Round(0)
	if !s.deviceActivity.reserve(id, now) {
		return
	}
	err := s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.TouchDeviceActivity(ctx, id, now, deviceActivityGranularity)
	})
	if err == nil {
		return
	}
	s.deviceActivity.release(id, now)
	if ended := ctx.Err(); ended != nil && errors.Is(err, ended) {
		s.logger.Debug("record device activity", "device_id", id, "error", err)
		return
	}
	s.logger.Warn("record device activity", "device_id", id, "error", err)
}
