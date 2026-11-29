package domain

import (
	"fmt"
	"time"
)

// TaskSlotVerification is the operator's setting that the host executor's
// slots verify one task's cordoned candidates instead of their own checks
// (docs/plan.md §5.7, Cordoned Verification; #3628). A task has it or
// doesn't, so the record names no class: it never picks a check or moves a
// candidate that doesn't self-check.
type TaskSlotVerification struct {
	TaskID TaskID `json:"task_id"`
	// SetBy is who set it: cli:<username> for an operator command.
	SetBy string    `json:"set_by"`
	SetAt time.Time `json:"set_at"`
}

// Validate refuses a setting that lacks its task, setter, or UTC time. The
// store re-runs it on every read.
func (s TaskSlotVerification) Validate() error {
	if s.TaskID == "" {
		return fmt.Errorf("task slot verification task id: %w", ErrEmptyID)
	}
	if err := validateSettingsSetter(s.SetBy, s.SetAt); err != nil {
		return fmt.Errorf("task %q slot verification %w", s.TaskID, err)
	}
	return nil
}
