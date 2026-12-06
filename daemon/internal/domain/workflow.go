package domain

import "fmt"

type InitiatorConfig struct {
	Type  InitiatorType `json:"type"`
	Label string        `json:"label,omitempty"`
	Mode  InitiatorMode `json:"mode,omitempty"`
}

func (c InitiatorConfig) Validate() error {
	if !c.Type.valid() {
		return fmt.Errorf("initiator type %q: %w", c.Type, ErrInvalidInitiatorType)
	}
	switch c.Type {
	case InitiatorTypeManual:
		if c.Label != "" || c.Mode != "" {
			return fmt.Errorf("manual initiator carries label or mode: %w", ErrInitiatorInconsistent)
		}
	case InitiatorTypeLabel:
		if c.Label == "" {
			return fmt.Errorf("label initiator label: %w", ErrEmptyField)
		}
		if !c.Mode.valid() {
			return fmt.Errorf("label initiator mode %q: %w", c.Mode, ErrInvalidInitiatorMode)
		}
	}
	return nil
}
