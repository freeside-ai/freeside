package signet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const testNoticeTimeout = 10 * time.Second

const testNoticeMinInterval = 30 * time.Second

type DeviceTestNotificationOutcome string

const (
	DeviceTestNotificationAccepted            DeviceTestNotificationOutcome = "accepted"
	DeviceTestNotificationProviderRejected    DeviceTestNotificationOutcome = "provider_rejected"
	DeviceTestNotificationTransportFailed     DeviceTestNotificationOutcome = "transport_failed"
	DeviceTestNotificationNotifierUnavailable DeviceTestNotificationOutcome = "notifier_unavailable"
)

var AllDeviceTestNotificationOutcomes = []DeviceTestNotificationOutcome{
	DeviceTestNotificationAccepted,
	DeviceTestNotificationProviderRejected,
	DeviceTestNotificationTransportFailed,
	DeviceTestNotificationNotifierUnavailable,
}

func (o DeviceTestNotificationOutcome) valid() bool {
	switch o {
	case DeviceTestNotificationAccepted, DeviceTestNotificationProviderRejected,
		DeviceTestNotificationTransportFailed, DeviceTestNotificationNotifierUnavailable:
		return true
	default:
		return false
	}
}

type DeviceTestNotification struct {
	Outcome          DeviceTestNotificationOutcome `json:"outcome"`
	ProviderStatus   *int                          `json:"provider_status"`
	TransportFailure *string                       `json:"transport_failure"`
}

const testNoticeRateLimitMessage = "test notification sent too recently"

type TestNoticeRateLimitError struct {
	RetryAfter time.Duration
}

func (e *TestNoticeRateLimitError) Error() string { return testNoticeRateLimitMessage }

func (s *Service) SendTestNotice(ctx context.Context, deviceID domain.DeviceID) error {
	return s.sendTestNotice(ctx, deviceID, nil)
}

func (s *Service) SendDeviceTestNotification(
	ctx context.Context, deviceID domain.DeviceID,
) (DeviceTestNotification, error) {
	err := s.sendTestNotice(ctx, deviceID, func() error {
		return s.admitDeviceTestNotice(deviceID)
	})
	if err == nil {
		return DeviceTestNotification{Outcome: DeviceTestNotificationAccepted}, nil
	}
	var rejected *ChannelRejectionError
	if errors.As(err, &rejected) {
		status := rejected.Status
		return DeviceTestNotification{
			Outcome:        DeviceTestNotificationProviderRejected,
			ProviderStatus: &status,
		}, nil
	}
	var transport *ChannelTransportError
	if errors.As(err, &transport) {
		kind := transport.Kind
		return DeviceTestNotification{
			Outcome:          DeviceTestNotificationTransportFailed,
			TransportFailure: &kind,
		}, nil
	}
	if errors.Is(err, ErrNotifierUnavailable) {
		return DeviceTestNotification{Outcome: DeviceTestNotificationNotifierUnavailable}, nil
	}
	return DeviceTestNotification{}, err
}

func (s *Service) sendTestNotice(ctx context.Context, deviceID domain.DeviceID, admit func() error) error {
	err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		device, err := tx.GetDevice(ctx, deviceID)
		if err != nil {
			return err
		}
		if device.Status != domain.DeviceActive {
			return fmt.Errorf("device %q: %w", deviceID, ErrDeviceNotActive)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.ntfy == nil {
		return ErrNotifierUnavailable
	}
	if err := s.ntfy.validate(); err != nil {
		return fmt.Errorf("%w: %w", err, ErrNotifierUnavailable)
	}
	if admit != nil {
		if err := admit(); err != nil {
			return err
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, testNoticeTimeout)
	defer cancel()
	return s.ntfy.publish(sendCtx, notification{
		topic:    s.ntfy.topic(deviceID),
		title:    "Freeside test notification",
		body:     "Tap to open Freeside.",
		click:    inboxLink,
		priority: domain.PriorityNormal,
	})
}

func (s *Service) admitDeviceTestNotice(deviceID domain.DeviceID) error {
	s.testNoticeMu.Lock()
	defer s.testNoticeMu.Unlock()
	now := s.now()
	if last, ok := s.testNoticeLastSent[deviceID]; ok {
		elapsed := now.Sub(last)
		if elapsed < testNoticeMinInterval {
			return &TestNoticeRateLimitError{RetryAfter: testNoticeMinInterval - elapsed}
		}
	}
	if s.testNoticeLastSent == nil {
		s.testNoticeLastSent = make(map[domain.DeviceID]time.Time)
	}
	s.testNoticeLastSent[deviceID] = now
	return nil
}

func retryAfterSeconds(remaining time.Duration) int {
	if remaining <= time.Second {
		return 1
	}
	return int((remaining + time.Second - 1) / time.Second)
}

func (h httpHandler) sendDeviceTestNotification(
	w http.ResponseWriter, r *http.Request, deviceID domain.DeviceID,
) {
	if domain.DeviceID(r.PathValue("device_id")) != deviceID {
		writeJSON(w, http.StatusNotFound, errorResponse{Message: "not found"})
		return
	}
	result, err := h.service.SendDeviceTestNotification(r.Context(), deviceID)
	if err != nil {
		if errors.Is(err, ErrDeviceNotActive) {
			writeJSON(w, http.StatusForbidden, errorResponse{Message: ErrDeviceNotActive.Error()})
			return
		}
		var limited *TestNoticeRateLimitError
		if errors.As(err, &limited) {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(limited.RetryAfter)))
			writeJSON(w, http.StatusTooManyRequests, errorResponse{Message: testNoticeRateLimitMessage})
			return
		}
		writeReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
