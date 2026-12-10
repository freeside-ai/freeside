package signet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	maxDeliveryAttempts    = 6
	firstDeliveryRetryWait = time.Minute
	deliveryPassMinGap     = time.Second
)

type owedDelivery struct {
	itemID   domain.ItemID
	deviceID domain.DeviceID
}

func switchOwes(pref domain.DeviceNotificationPreference, found bool, item domain.AttentionItem) bool {
	return found && pref.Enabled && item.CreatedAt != nil && !item.CreatedAt.Before(pref.UpdatedAt)
}

func owedDeliveries(
	items []domain.AttentionItem, devices []domain.Device,
	preferences map[domain.DeviceID]domain.DeviceNotificationPreference,
	deliveries []domain.AttentionDelivery, now time.Time,
) []owedDelivery {
	type history struct {
		attempts      int
		lastSubmitted time.Time
		settled       bool
	}
	histories := map[owedDelivery]*history{}
	for _, d := range deliveries {
		if d.Channel != channelNtfy {
			continue
		}
		key := owedDelivery{itemID: d.ItemID, deviceID: d.DeviceID}
		h := histories[key]
		if h == nil {
			h = &history{}
			histories[key] = h
		}
		switch d.Status {
		case domain.DeliverySubmitted:
		case domain.DeliveryChannelAccepted, domain.DeliveryOpened:
			h.settled = true
		}
		if d.Attempt > h.attempts {
			h.attempts = d.Attempt
			h.lastSubmitted = d.SubmittedAt
		}
	}

	var owed []owedDelivery
	for _, item := range items {
		if item.Status != domain.StatusOpen {
			continue
		}
		for _, device := range devices {
			if device.Status != domain.DeviceActive || !device.Scope.ReceivesDeliveries() {
				continue
			}
			pref, ok := preferences[device.ID]
			if !switchOwes(pref, ok, item) || item.CreatedAt.Before(device.PairedAt) {
				continue
			}
			key := owedDelivery{itemID: item.ID, deviceID: device.ID}
			if h := histories[key]; h != nil {
				if h.settled || h.attempts >= maxDeliveryAttempts {
					continue
				}
				if now.Before(h.lastSubmitted.Add(deliveryRetryWait(h.attempts))) {
					continue
				}
			}
			owed = append(owed, key)
		}
	}
	return owed
}

func (s *Service) warnUnseenItems(items []domain.AttentionItem, devices []domain.Device) {
	for _, device := range devices {
		if device.Status == domain.DeviceActive && device.Scope.ReceivesDeliveries() {
			return
		}
	}
	s.unseenMu.Lock()
	defer s.unseenMu.Unlock()
	for _, item := range items {
		if item.Status != domain.StatusOpen {
			continue
		}
		if _, warned := s.unseenWarned[item.ID]; warned {
			continue
		}
		if s.unseenWarned == nil {
			s.unseenWarned = map[domain.ItemID]struct{}{}
		}
		s.unseenWarned[item.ID] = struct{}{}
		s.logger.Warn("attention item open with no paired device; pair a client with freesided pairing-code",
			"item_id", item.ID, "item_type", item.Type)
	}
}

func deliveryRetryWait(failed int) time.Duration {
	return firstDeliveryRetryWait << (failed - 1)
}

type DeliveryFailure struct {
	ItemID   domain.ItemID
	DeviceID domain.DeviceID
	Attempt  int
	Final    bool
	Err      error
}

func (f *DeliveryFailure) Error() string {
	return fmt.Sprintf("notify device %s of item %s: %v", f.DeviceID, f.ItemID, f.Err)
}

func (f *DeliveryFailure) Unwrap() error { return f.Err }

func (s *Service) DeliverOwed(ctx context.Context, report func(error)) error {
	now := s.now().UTC()
	var (
		items       []domain.AttentionItem
		devices     []domain.Device
		preferences map[domain.DeviceID]domain.DeviceNotificationPreference
		deliveries  []domain.AttentionDelivery
	)
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		for _, itemType := range domain.AllAttentionTypes {
			open, err := tx.ListOpenAttentionItems(ctx, itemType)
			if err != nil {
				return err
			}
			for _, item := range open {
				if snoozed, err := proposalSnoozed(ctx, tx, item, now); err != nil {
					return err
				} else if !snoozed {
					items = append(items, item)
				}
			}
		}
		listedDevices, err := tx.ListDevices(ctx)
		if err != nil {
			return err
		}
		for _, device := range listedDevices {
			devices = append(devices, device.Value)
		}
		if preferences, err = tx.ListDeviceNotificationPreferences(ctx); err != nil {
			return err
		}
		listedDeliveries, err := tx.ListAttentionDeliveries(ctx)
		if err != nil {
			return err
		}
		for _, delivery := range listedDeliveries {
			deliveries = append(deliveries, delivery.Value)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("attention deliveries: read state: %w", err)
	}
	s.warnUnseenItems(items, devices)

	for _, owed := range owedDeliveries(items, devices, preferences, deliveries, now) {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := s.submitDelivery(ctx, owed.itemID, owed.deviceID, true)
		switch {
		case err == nil:
		case errors.Is(err, ErrItemNotOpenForDelivery), errors.Is(err, ErrProposalSnoozed),
			errors.Is(err, ErrDeviceNotActive), errors.Is(err, store.ErrNotFound),
			errors.Is(err, errNotificationsOff):
		case ctx.Err() != nil && errors.Is(err, ctx.Err()):
			return ctx.Err()
		case report != nil:
			report(&DeliveryFailure{
				ItemID: owed.itemID, DeviceID: owed.deviceID,
				Attempt: row.Attempt, Final: row.Attempt >= maxDeliveryAttempts, Err: err,
			})
		}
	}
	return nil
}

func runDeliveryPasses(ctx context.Context, interval, gap time.Duration, changed func() <-chan struct{}, pass func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		wake := changed()
		pass()
		select {
		case <-ctx.Done():
			return
		case <-time.After(gap):
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (s *Service) RunDeliveries(ctx context.Context, interval time.Duration, report func(error)) error {
	if interval <= 0 {
		return errors.New("attention deliveries: interval must be positive")
	}
	if s.ntfy == nil {
		return fmt.Errorf("attention deliveries: %w", ErrNotifierUnavailable)
	}
	if err := s.ntfy.validate(); err != nil {
		return fmt.Errorf("attention deliveries: %w: %w", err, ErrNotifierUnavailable)
	}
	runDeliveryPasses(ctx, interval, min(deliveryPassMinGap, interval), s.store.RevisionChanged, func() {
		if err := s.DeliverOwed(ctx, report); err != nil && ctx.Err() == nil && report != nil {
			report(err)
		}
	})
	return nil
}
