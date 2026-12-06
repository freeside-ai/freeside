package domain

import (
	"fmt"
	"time"
)

type TaskSlotVerification struct {
	TaskID TaskID    `json:"task_id"`
	SetBy  string    `json:"set_by"`
	SetAt  time.Time `json:"set_at"`
}

func (s TaskSlotVerification) Validate() error {
	if s.TaskID == "" {
		return fmt.Errorf("task slot verification task id: %w", ErrEmptyID)
	}
	if err := validateSettingsSetter(s.SetBy, s.SetAt); err != nil {
		return fmt.Errorf("task %q slot verification %w", s.TaskID, err)
	}
	return nil
}
