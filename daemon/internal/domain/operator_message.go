package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxOperatorMessageBytes = 8 << 10

const MaxOperatorMessageCommandIDBytes = 256

type OperatorMessageState string

const (
	OperatorMessageRecorded  OperatorMessageState = "recorded"
	OperatorMessageDelivered OperatorMessageState = "delivered"
	OperatorMessageRefused   OperatorMessageState = "refused"
)

var AllOperatorMessageStates = []OperatorMessageState{
	OperatorMessageRecorded, OperatorMessageDelivered, OperatorMessageRefused,
}

func (s OperatorMessageState) valid() bool {
	switch s {
	case OperatorMessageRecorded, OperatorMessageDelivered, OperatorMessageRefused:
		return true
	default:
		return false
	}
}

type OperatorMessageRefusal string

const (
	OperatorMessageRefusalRunEnded        OperatorMessageRefusal = "run_ended"
	OperatorMessageRefusalInputClosed     OperatorMessageRefusal = "input_closed"
	OperatorMessageRefusalNotStreamed     OperatorMessageRefusal = "not_streamed"
	OperatorMessageRefusalNotTaken        OperatorMessageRefusal = "not_taken"
	OperatorMessageRefusalNotStarted      OperatorMessageRefusal = "not_started"
	OperatorMessageRefusalDeliveryUnknown OperatorMessageRefusal = "delivery_unknown"
)

var AllOperatorMessageRefusals = []OperatorMessageRefusal{
	OperatorMessageRefusalRunEnded, OperatorMessageRefusalInputClosed, OperatorMessageRefusalNotStreamed,
	OperatorMessageRefusalNotTaken, OperatorMessageRefusalNotStarted, OperatorMessageRefusalDeliveryUnknown,
}

func (r OperatorMessageRefusal) valid() bool {
	switch r {
	case OperatorMessageRefusalRunEnded, OperatorMessageRefusalInputClosed, OperatorMessageRefusalNotStreamed,
		OperatorMessageRefusalNotTaken, OperatorMessageRefusalNotStarted, OperatorMessageRefusalDeliveryUnknown:
		return true
	default:
		return false
	}
}

func ValidateOperatorMessageText(text string) error {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || len(text) > MaxOperatorMessageBytes {
		return fmt.Errorf("%w: it must be UTF-8 text of 1 to %d bytes", ErrInvalidOperatorMessageText,
			MaxOperatorMessageBytes)
	}
	return nil
}

type OperatorMessageRequest struct {
	CommandID    string       `json:"command_id"`
	Sender       string       `json:"sender"`
	RunID        RunID        `json:"run_id"`
	InvocationID InvocationID `json:"invocation_id"`
	Text         string       `json:"text"`
}

func (r OperatorMessageRequest) Validate() error {
	if r.CommandID == "" || r.Sender == "" || r.RunID == "" || r.InvocationID == "" {
		return fmt.Errorf("operator message: %w", ErrEmptyID)
	}
	if len(r.CommandID) > MaxOperatorMessageCommandIDBytes {
		return fmt.Errorf("operator message: %w", ErrInvalidOperatorMessageCommandID)
	}
	return ValidateOperatorMessageText(r.Text)
}

type OperatorMessage struct {
	OperatorMessageRequest
	Ordinal    int64                   `json:"ordinal"`
	RecordedAt time.Time               `json:"recorded_at"`
	State      OperatorMessageState    `json:"state"`
	SettledAt  *time.Time              `json:"settled_at"`
	Refusal    *OperatorMessageRefusal `json:"refusal"`
}

func NewOperatorMessage(request OperatorMessageRequest, ordinal int64, now time.Time) (OperatorMessage, error) {
	m := OperatorMessage{
		OperatorMessageRequest: request, Ordinal: ordinal, RecordedAt: now, State: OperatorMessageRecorded,
	}
	return m, m.Validate()
}

func (m OperatorMessage) Validate() error {
	if err := m.OperatorMessageRequest.Validate(); err != nil {
		return err
	}
	if m.Ordinal < 1 || m.RecordedAt.IsZero() {
		return fmt.Errorf("operator message %q: %w", m.CommandID, ErrInvalidOperatorMessageSettlement)
	}
	if !m.State.valid() {
		return fmt.Errorf("operator message %q: %w", m.CommandID, ErrInvalidOperatorMessageState)
	}
	settled := m.State != OperatorMessageRecorded
	if settled != (m.SettledAt != nil) || (m.SettledAt != nil && m.SettledAt.Before(m.RecordedAt)) {
		return fmt.Errorf("operator message %q: %w", m.CommandID, ErrInvalidOperatorMessageSettlement)
	}
	if (m.State == OperatorMessageRefused) != (m.Refusal != nil) {
		return fmt.Errorf("operator message %q: %w", m.CommandID, ErrInvalidOperatorMessageSettlement)
	}
	if m.Refusal != nil && !m.Refusal.valid() {
		return fmt.Errorf("operator message %q: %w", m.CommandID, ErrInvalidOperatorMessageRefusal)
	}
	return nil
}

func (m OperatorMessage) Settle(refusal *OperatorMessageRefusal, now time.Time) (OperatorMessage, error) {
	if m.State != OperatorMessageRecorded {
		return OperatorMessage{}, fmt.Errorf("operator message %q is %s: %w", m.CommandID, m.State,
			ErrOperatorMessageSettled)
	}
	if now.Before(m.RecordedAt) {
		now = m.RecordedAt
	}
	m.State, m.SettledAt, m.Refusal = OperatorMessageDelivered, &now, nil
	if refusal != nil {
		reason := *refusal
		m.State, m.Refusal = OperatorMessageRefused, &reason
	}
	return m, m.Validate()
}
