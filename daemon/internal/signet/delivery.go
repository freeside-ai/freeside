package signet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const sendPhaseTimeout = 30 * time.Second

var ErrNotifierUnavailable = errors.New("notification channel is not configured")

var ErrItemNotOpenForDelivery = errors.New("item is not open for delivery")

var errNotificationsOff = errors.New("device notifications are off for this item")

func (s *Service) SubmitDelivery(ctx context.Context, itemID domain.ItemID, deviceID domain.DeviceID) (domain.AttentionDelivery, error) {
	return s.submitDelivery(ctx, itemID, deviceID, false)
}

func (s *Service) submitDelivery(
	ctx context.Context, itemID domain.ItemID, deviceID domain.DeviceID, honorSwitch bool,
) (domain.AttentionDelivery, error) {
	if s.ntfy == nil {
		return domain.AttentionDelivery{}, fmt.Errorf("submit delivery %s/%s: %w", itemID, deviceID, ErrNotifierUnavailable)
	}
	if err := s.ntfy.validate(); err != nil {
		return domain.AttentionDelivery{}, fmt.Errorf("submit delivery %s/%s: %w: %w", itemID, deviceID, err, ErrNotifierUnavailable)
	}
	if err := s.convergeProposalSnoozes(ctx, s.now().UTC()); err != nil {
		return domain.AttentionDelivery{}, fmt.Errorf("submit delivery %s/%s proposal snoozes: %w", itemID, deviceID, err)
	}

	var (
		row  domain.AttentionDelivery
		hint notification
	)
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateActiveOperator(ctx, tx, deviceID); err != nil {
			return err
		}
		item, _, err := visibleItem(ctx, &tx.ReadTx, itemID)
		if err != nil {
			return err
		}
		if item.Status != domain.StatusOpen {
			return fmt.Errorf("item %q is %s: %w", itemID, item.Status, ErrItemNotOpenForDelivery)
		}
		if honorSwitch {
			pref, err := tx.GetDeviceNotificationPreference(ctx, deviceID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if !switchOwes(pref, err == nil, item) {
				return errNotificationsOff
			}
		}
		if snoozed, err := proposalSnoozed(ctx, tx, item, s.now().UTC()); err != nil {
			return err
		} else if snoozed {
			return ErrProposalSnoozed
		}
		attempt, err := nextAttempt(ctx, tx, itemID, deviceID)
		if err != nil {
			return err
		}
		row = domain.AttentionDelivery{
			ItemID: itemID, DeviceID: deviceID, Channel: channelNtfy, Attempt: attempt,
			SubmittedAt: s.now().UTC(), Status: domain.DeliverySubmitted,
		}
		if err := tx.PutAttentionDelivery(ctx, row); err != nil {
			return err
		}
		if err := recomputeItemTiming(ctx, tx, itemID); err != nil {
			return err
		}
		hint = s.ntfy.notificationFor(item, deviceID, row.Attempt)
		return nil
	})
	if err != nil {
		return domain.AttentionDelivery{}, fmt.Errorf("submit delivery %s/%s: %w", itemID, deviceID, err)
	}

	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendPhaseTimeout)
	defer cancel()

	if err := s.ntfy.publish(sendCtx, hint); err != nil {
		return row, fmt.Errorf("submit delivery %s/%s attempt %d: %w", itemID, deviceID, row.Attempt, err)
	}

	var accepted domain.AttentionDelivery
	err = s.store.Write(sendCtx, func(tx *store.WriteTx) error {
		current, err := tx.GetAttentionDelivery(sendCtx, itemID, deviceID, channelNtfy, row.Attempt)
		if err != nil {
			return err
		}
		if current.Status != domain.DeliverySubmitted {
			accepted = current
			return errReplay
		}
		now := s.now().UTC()
		current.ChannelAcceptedAt = &now
		current.Status = domain.DeliveryChannelAccepted
		if err := tx.PutAttentionDelivery(sendCtx, current); err != nil {
			return err
		}
		if err := recomputeItemTiming(sendCtx, tx, itemID); err != nil {
			return err
		}
		accepted = current
		return nil
	})
	if err != nil && !errors.Is(err, errReplay) {
		return domain.AttentionDelivery{}, fmt.Errorf("submit delivery %s/%s attempt %d: record acceptance: %w",
			itemID, deviceID, row.Attempt, err)
	}
	return accepted, nil
}

func nextAttempt(ctx context.Context, tx *store.WriteTx, itemID domain.ItemID, deviceID domain.DeviceID) (int, error) {
	values, err := tx.ListAttentionDeliveries(ctx)
	if err != nil {
		return 0, err
	}
	next := 1
	for _, value := range values {
		d := value.Value
		if d.ItemID == itemID && d.DeviceID == deviceID && d.Channel == channelNtfy && d.Attempt >= next {
			next = d.Attempt + 1
		}
	}
	return next, nil
}

func (s *Service) RecordDeliveryOpened(ctx context.Context, itemID domain.ItemID, deviceID domain.DeviceID, channel string, attempt int) (domain.AttentionDelivery, error) {
	var out domain.AttentionDelivery
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := gateActiveOperator(ctx, tx, deviceID); err != nil {
			return err
		}
		if _, _, err := visibleItem(ctx, &tx.ReadTx, itemID); err != nil {
			return err
		}
		row, err := tx.GetAttentionDelivery(ctx, itemID, deviceID, channel, attempt)
		if err != nil {
			return err
		}
		if row.Status == domain.DeliveryOpened {
			out = row
			return errReplay
		}
		now := s.now().UTC()
		row.OpenedAt = &now
		row.Status = domain.DeliveryOpened
		if err := tx.PutAttentionDelivery(ctx, row); err != nil {
			return err
		}
		if err := recomputeItemTiming(ctx, tx, itemID); err != nil {
			return err
		}
		out = row
		return nil
	})
	if err != nil && !errors.Is(err, errReplay) {
		return domain.AttentionDelivery{}, fmt.Errorf("record delivery %s/%s/%s/%d opened: %w",
			itemID, deviceID, channel, attempt, err)
	}
	return out, nil
}

func (s *Service) ReportDeliveryOpened(ctx context.Context, itemID domain.ItemID, deviceID domain.DeviceID, channel string, attempt int) (AttentionDeliverySnapshot, error) {
	if _, err := s.RecordDeliveryOpened(ctx, itemID, deviceID, channel, attempt); err != nil {
		return AttentionDeliverySnapshot{}, err
	}
	var out AttentionDeliverySnapshot
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		_, itemState, err := visibleItem(ctx, tx, itemID)
		if err != nil {
			return err
		}
		if err := validateSnapshot(state, itemState); err != nil {
			return err
		}
		values, err := tx.ListAttentionDeliveries(ctx)
		if err != nil {
			return err
		}
		for _, value := range values {
			d := value.Value
			if d.ItemID != itemID || d.DeviceID != deviceID || d.Channel != channel || d.Attempt != attempt {
				continue
			}
			if err := validateSnapshot(state, value.Snapshot); err != nil {
				return err
			}
			out = deliverySnapshot(d, value.Snapshot)
			return nil
		}
		return store.ErrNotFound
	})
	if err != nil {
		return AttentionDeliverySnapshot{}, fmt.Errorf("report delivery %s/%s/%s/%d opened: %w",
			itemID, deviceID, channel, attempt, err)
	}
	return out, nil
}

func recomputeItemTiming(ctx context.Context, tx *store.WriteTx, itemID domain.ItemID) error {
	item, _, err := tx.GetAttentionItemSnapshot(ctx, itemID)
	if err != nil {
		return err
	}
	values, err := tx.ListAttentionDeliveries(ctx)
	if err != nil {
		return err
	}
	deliveries := make([]domain.AttentionDelivery, 0, len(values))
	for _, value := range values {
		if value.Value.ItemID == itemID {
			deliveries = append(deliveries, value.Value)
		}
	}
	next, err := item.WithTiming(deliveries)
	if err != nil {
		return err
	}
	same, err := timingEqual(item.Timing, next.Timing)
	if err != nil {
		return err
	}
	if same {
		return nil
	}
	return tx.PutAttentionItemTiming(ctx, itemID, next.Timing)
}

func timingEqual(a, b domain.TimingSummary) (bool, error) {
	aj, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(aj, bj), nil
}
