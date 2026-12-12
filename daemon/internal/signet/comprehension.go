package signet

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (s *Service) RecordComprehensionEvent(
	ctx context.Context, in domain.ComprehensionEventInput,
) (domain.ComprehensionEvent, error) {
	var out domain.ComprehensionEvent
	firstView, err := s.isFirstSurfaceView(ctx, in)
	if err != nil {
		return domain.ComprehensionEvent{}, fmt.Errorf("record comprehension event %q/%q: %w", in.DeviceID, in.EventID, err)
	}
	if firstView {
		err = s.store.Write(ctx, func(tx *store.WriteTx) error {
			recorded, err := s.recordComprehensionEvent(ctx, &tx.InternalTx, in)
			if err != nil {
				return err
			}
			out = recorded
			return tx.PutAttentionItemView(ctx, domain.AttentionItemView{
				ItemID:                recorded.ItemID,
				DecisionSurfaceDigest: recorded.ItemDecisionSurfaceDigest,
				FirstOpenedAt:         recorded.ReceivedAt,
			})
		})
	} else {
		err = s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			recorded, err := s.recordComprehensionEvent(ctx, tx, in)
			if err != nil {
				return err
			}
			out = recorded
			return nil
		})
	}
	if err != nil {
		return domain.ComprehensionEvent{}, fmt.Errorf("record comprehension event %q/%q: %w", in.DeviceID, in.EventID, err)
	}
	return out, nil
}

func (s *Service) isFirstSurfaceView(ctx context.Context, in domain.ComprehensionEventInput) (bool, error) {
	if in.Kind != domain.ComprehensionCardOpened {
		return false, nil
	}
	first := false
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		_, _, err := tx.GetAttentionItemView(ctx, in.ItemID, in.ItemDecisionSurfaceDigest)
		switch {
		case errors.Is(err, store.ErrNotFound):
			first = true
			return nil
		case err != nil:
			s.logger.Warn("treat unreadable attention item view as present",
				"item_id", in.ItemID, "error", err)
			return nil
		default:
			return nil
		}
	})
	return first, err
}

func (s *Service) recordComprehensionEvent(
	ctx context.Context, tx *store.InternalTx, in domain.ComprehensionEventInput,
) (domain.ComprehensionEvent, error) {
	device, err := tx.GetDevice(ctx, in.DeviceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.ComprehensionEvent{}, fmt.Errorf("device %q: %w", in.DeviceID, ErrDeviceNotActive)
		}
		return domain.ComprehensionEvent{}, err
	}
	if device.Status != domain.DeviceActive {
		return domain.ComprehensionEvent{}, fmt.Errorf("device %q: %w", in.DeviceID, ErrDeviceNotActive)
	}
	if _, _, err := visibleItem(ctx, &tx.ReadTx, in.ItemID); err != nil {
		return domain.ComprehensionEvent{}, err
	}
	event, err := domain.NewComprehensionEvent(in, s.now().UTC())
	if err != nil {
		return domain.ComprehensionEvent{}, err
	}
	if event.Kind == domain.ComprehensionActionTaken ||
		event.Kind == domain.ComprehensionRecommendationOverride {
		command, err := tx.GetCommand(ctx, event.CommandID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return domain.ComprehensionEvent{}, fmt.Errorf("event %q command %q: %w", event.EventID, event.CommandID, ErrComprehensionEventUnbacked)
			}
			return domain.ComprehensionEvent{}, err
		}
		if command.DeviceID != event.DeviceID || command.ItemID != event.ItemID ||
			command.DecisionEvidence == nil || event.DecisionActionSurfaceDigest == nil ||
			command.DecisionEvidence.ActionSurfaceDigest != *event.DecisionActionSurfaceDigest {
			return domain.ComprehensionEvent{}, fmt.Errorf("event %q: %w", event.EventID, ErrComprehensionEventUnbacked)
		}
	}
	return tx.RecordComprehensionEvent(ctx, event)
}
