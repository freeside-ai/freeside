package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type UpdateDrainState string

const (
	UpdateDrainDraining UpdateDrainState = "draining"
	UpdateDrainLifted   UpdateDrainState = "lifted"
)

var AllUpdateDrainStates = []UpdateDrainState{
	UpdateDrainDraining,
	UpdateDrainLifted,
}

func (s UpdateDrainState) valid() bool {
	switch s {
	case UpdateDrainDraining, UpdateDrainLifted:
		return true
	default:
		return false
	}
}

type UpdateDrainTransition struct {
	State      UpdateDrainState `json:"state"`
	Build      Digest           `json:"build"`
	Forced     bool             `json:"forced"`
	OccurredAt time.Time        `json:"occurred_at"`
}

func (t UpdateDrainTransition) Validate() error {
	if !t.State.valid() {
		return fmt.Errorf("update drain state %q: %w", t.State, ErrInvalidUpdateDrainState)
	}
	if !contentaddr.Valid(string(t.Build)) {
		return fmt.Errorf("update drain build %q: %w", t.Build, ErrInvalidDigest)
	}
	if t.Forced && t.State != UpdateDrainDraining {
		return fmt.Errorf("update drain state %q: %w", t.State, ErrUpdateDrainLiftForced)
	}
	if t.OccurredAt.IsZero() {
		return fmt.Errorf("update drain occurred_at: %w", ErrMissingTimestamp)
	}
	if t.OccurredAt.Location() != time.UTC {
		return fmt.Errorf("update drain occurred_at: %w", ErrTimestampNotUTC)
	}
	return nil
}
