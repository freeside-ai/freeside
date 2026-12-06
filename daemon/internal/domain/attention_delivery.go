package domain

import (
	"fmt"
	"time"
)

type AttentionDelivery struct {
	ItemID            ItemID         `json:"item_id"`
	DeviceID          DeviceID       `json:"device_id"`
	Channel           string         `json:"channel"`
	Attempt           int            `json:"attempt"`
	SubmittedAt       time.Time      `json:"submitted_at"`
	ChannelAcceptedAt *time.Time     `json:"channel_accepted_at"`
	OpenedAt          *time.Time     `json:"opened_at"`
	Status            DeliveryStatus `json:"delivery_status"`
}

func (d AttentionDelivery) Validate() error {
	if d.ItemID == "" {
		return fmt.Errorf("delivery item_id: %w", ErrEmptyID)
	}
	if d.DeviceID == "" {
		return fmt.Errorf("delivery device_id: %w", ErrEmptyID)
	}
	if d.Channel == "" {
		return fmt.Errorf("delivery channel: %w", ErrEmptyField)
	}
	if d.Attempt < 1 {
		return fmt.Errorf("delivery attempt %d: %w", d.Attempt, ErrNonPositive)
	}
	if !d.Status.valid() {
		return fmt.Errorf("delivery status %q: %w", d.Status, ErrInvalidDeliveryStatus)
	}
	if d.SubmittedAt.IsZero() {
		return fmt.Errorf("delivery submitted_at: %w", ErrEmptyField)
	}
	switch d.Status {
	case DeliverySubmitted:
		if d.ChannelAcceptedAt != nil || d.OpenedAt != nil {
			return fmt.Errorf("delivery status %q with a later receipt: %w", d.Status, ErrStatusTimestampTooStrong)
		}
	case DeliveryChannelAccepted:
		if d.ChannelAcceptedAt == nil {
			return fmt.Errorf("delivery status %q without channel_accepted_at: %w", d.Status, ErrStatusMissingTimestamp)
		}
		if d.OpenedAt != nil {
			return fmt.Errorf("delivery status %q with an opened_at: %w", d.Status, ErrStatusTimestampTooStrong)
		}
	case DeliveryOpened:
		if d.OpenedAt == nil {
			return fmt.Errorf("delivery status %q without opened_at: %w", d.Status, ErrStatusMissingTimestamp)
		}
	}
	if d.ChannelAcceptedAt != nil && d.ChannelAcceptedAt.Before(d.SubmittedAt) {
		return fmt.Errorf("delivery channel_accepted_at before submitted_at: %w", ErrTimestampOutOfOrder)
	}
	if d.OpenedAt != nil && d.OpenedAt.Before(d.SubmittedAt) {
		return fmt.Errorf("delivery opened_at before submitted_at: %w", ErrTimestampOutOfOrder)
	}
	if d.ChannelAcceptedAt != nil && d.OpenedAt != nil && d.OpenedAt.Before(*d.ChannelAcceptedAt) {
		return fmt.Errorf("delivery opened_at before channel_accepted_at: %w", ErrTimestampOutOfOrder)
	}
	return nil
}

type TimingSummary struct {
	DeliveryCount     int            `json:"delivery_count"`
	FirstSubmittedAt  *time.Time     `json:"first_submitted_at"`
	FirstAcceptedAt   *time.Time     `json:"first_accepted_at"`
	FirstOpenedAt     *time.Time     `json:"first_opened_at"`
	SubmitToFirstOpen *time.Duration `json:"submit_to_first_open"`
}

func (s TimingSummary) Validate() error {
	if s.DeliveryCount < 0 {
		return fmt.Errorf("timing delivery_count %d: %w", s.DeliveryCount, ErrInconsistentTiming)
	}
	for _, e := range []struct {
		name string
		at   *time.Time
	}{{"first_submitted_at", s.FirstSubmittedAt}, {"first_accepted_at", s.FirstAcceptedAt}, {"first_opened_at", s.FirstOpenedAt}} {
		if e.at != nil && e.at.IsZero() {
			return fmt.Errorf("timing %s is zero: %w", e.name, ErrInconsistentTiming)
		}
	}
	hasReceipt := s.FirstAcceptedAt != nil || s.FirstOpenedAt != nil
	if s.DeliveryCount == 0 && (s.FirstSubmittedAt != nil || hasReceipt) {
		return fmt.Errorf("timing has no deliveries but carries a receipt: %w", ErrInconsistentTiming)
	}
	if s.DeliveryCount > 0 && s.FirstSubmittedAt == nil {
		return fmt.Errorf("timing has deliveries but no first_submitted_at: %w", ErrInconsistentTiming)
	}
	if hasReceipt && s.FirstSubmittedAt == nil {
		return fmt.Errorf("timing carries a receipt with no submission: %w", ErrInconsistentTiming)
	}
	if s.FirstAcceptedAt != nil && s.FirstAcceptedAt.Before(*s.FirstSubmittedAt) {
		return fmt.Errorf("timing first_accepted_at before first_submitted_at: %w", ErrInconsistentTiming)
	}
	if s.FirstOpenedAt != nil && s.FirstOpenedAt.Before(*s.FirstSubmittedAt) {
		return fmt.Errorf("timing first_opened_at before first_submitted_at: %w", ErrInconsistentTiming)
	}
	bothEndpoints := s.FirstSubmittedAt != nil && s.FirstOpenedAt != nil
	switch {
	case s.SubmitToFirstOpen == nil && bothEndpoints:
		return fmt.Errorf("timing submit_to_first_open missing: %w", ErrInconsistentTiming)
	case s.SubmitToFirstOpen != nil && !bothEndpoints:
		return fmt.Errorf("timing submit_to_first_open without both endpoints: %w", ErrInconsistentTiming)
	case s.SubmitToFirstOpen != nil && *s.SubmitToFirstOpen != s.FirstOpenedAt.Sub(*s.FirstSubmittedAt):
		return fmt.Errorf("timing submit_to_first_open mismatched: %w", ErrInconsistentTiming)
	}
	return nil
}

type deliveryKey struct {
	device  DeviceID
	channel string
	attempt int
}

func TimingAggregates(deliveries []AttentionDelivery) TimingSummary {
	sum := TimingSummary{DeliveryCount: len(deliveries)}
	for _, d := range deliveries {
		sum.FirstSubmittedAt = earlier(sum.FirstSubmittedAt, &d.SubmittedAt)
		sum.FirstAcceptedAt = earlier(sum.FirstAcceptedAt, d.ChannelAcceptedAt)
		sum.FirstOpenedAt = earlier(sum.FirstOpenedAt, d.OpenedAt)
	}
	if sum.FirstSubmittedAt != nil && sum.FirstOpenedAt != nil {
		gap := sum.FirstOpenedAt.Sub(*sum.FirstSubmittedAt)
		sum.SubmitToFirstOpen = &gap
	}
	return sum
}

func earlier(cur, candidate *time.Time) *time.Time {
	if candidate == nil || candidate.IsZero() {
		return cur
	}
	if cur == nil || candidate.Before(*cur) {
		c := *candidate
		return &c
	}
	return cur
}
