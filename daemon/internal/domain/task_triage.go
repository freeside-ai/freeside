package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type TriageOutcome string

const (
	TriageOutcomeAnswered      TriageOutcome = "answered"
	TriageOutcomeCallFailed    TriageOutcome = "call_failed"
	TriageOutcomeInvalidAnswer TriageOutcome = "invalid_answer"
	TriageOutcomeBudgetSpent   TriageOutcome = "budget_spent"
	TriageOutcomeNoTriagerLine TriageOutcome = "no_triager_line"
)

var AllTriageOutcomes = []TriageOutcome{
	TriageOutcomeAnswered, TriageOutcomeCallFailed, TriageOutcomeInvalidAnswer,
	TriageOutcomeBudgetSpent, TriageOutcomeNoTriagerLine,
}

func (o TriageOutcome) valid() bool {
	switch o {
	case TriageOutcomeAnswered, TriageOutcomeCallFailed, TriageOutcomeInvalidAnswer,
		TriageOutcomeBudgetSpent, TriageOutcomeNoTriagerLine:
		return true
	default:
		return false
	}
}

type TriageTier string

const (
	TriageTierStandard  TriageTier = "standard"
	TriageTierEscalated TriageTier = "escalated"
)

var AllTriageTiers = []TriageTier{TriageTierStandard, TriageTierEscalated}

func (t TriageTier) valid() bool {
	switch t {
	case TriageTierStandard, TriageTierEscalated:
		return true
	default:
		return false
	}
}

const maxTriageReasonBytes = 1024

type TaskTriage struct {
	TaskID     TaskID        `json:"task_id"`
	Outcome    TriageOutcome `json:"outcome"`
	Tier       *TriageTier   `json:"tier"`
	Reason     *string       `json:"reason"`
	Escalated  bool          `json:"escalated"`
	RecordedAt time.Time     `json:"recorded_at"`
}

func TriageEscalates(outcome TriageOutcome, tier *TriageTier) bool {
	return outcome != TriageOutcomeAnswered || tier == nil || *tier != TriageTierStandard
}

func (t TaskTriage) Validate() error {
	if t.TaskID == "" {
		return fmt.Errorf("task triage task_id: %w", ErrEmptyID)
	}
	if err := validateTriageOutcome(t.Outcome, t.Tier, t.Reason, t.Escalated); err != nil {
		return fmt.Errorf("task triage %s %w", t.TaskID, err)
	}
	if t.RecordedAt.IsZero() {
		return fmt.Errorf("task triage %s recorded_at: %w", t.TaskID, ErrMissingTimestamp)
	}
	if t.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("task triage %s recorded_at: %w", t.TaskID, ErrTimestampNotUTC)
	}
	return nil
}

func validateTriageOutcome(outcome TriageOutcome, tier *TriageTier, reason *string, escalated bool) error {
	if !outcome.valid() {
		return fmt.Errorf("outcome %q: %w", outcome, ErrInvalidTriageOutcome)
	}
	if (tier != nil) != (outcome == TriageOutcomeAnswered) {
		return fmt.Errorf("outcome %s tier: %w", outcome, ErrTaskTriageInconsistent)
	}
	if tier != nil && !tier.valid() {
		return fmt.Errorf("tier %q: %w", *tier, ErrInvalidTriageTier)
	}
	if escalated != TriageEscalates(outcome, tier) {
		return fmt.Errorf("outcome %s escalated %t: %w", outcome, escalated, ErrTaskTriageInconsistent)
	}
	if reason != nil {
		if strings.TrimSpace(*reason) == "" || !utf8.ValidString(*reason) || len(*reason) > maxTriageReasonBytes {
			return fmt.Errorf("reason: %w", ErrTaskTriageInconsistent)
		}
	}
	return nil
}
