package domain

import (
	"fmt"
	"time"
)

type ExecutionMode string

const (
	ExecutionModeCordoned ExecutionMode = "cordoned"
	ExecutionModeWard     ExecutionMode = "ward"
)

var AllExecutionModes = []ExecutionMode{ExecutionModeCordoned, ExecutionModeWard}

func (m ExecutionMode) valid() bool {
	switch m {
	case ExecutionModeCordoned, ExecutionModeWard:
		return true
	default:
		return false
	}
}

func (m ExecutionMode) Validate() error {
	if !m.valid() {
		return fmt.Errorf("execution mode %q: %w", m, ErrInvalidExecutionMode)
	}
	return nil
}

func (m ExecutionMode) WriterBackend() RunnerBackendClass {
	switch m {
	case ExecutionModeWard:
		return BackendFreshVMReadOnlyVolumeHandoff
	case ExecutionModeCordoned:
		return BackendCordonedHostProcess
	}
	return ""
}

type TaskExecutionMode struct {
	TaskID TaskID        `json:"task_id"`
	Mode   ExecutionMode `json:"mode"`
	SetBy  string        `json:"set_by"`
	SetAt  time.Time     `json:"set_at"`
}

func (r TaskExecutionMode) Validate() error {
	if r.TaskID == "" {
		return fmt.Errorf("task execution mode task id: %w", ErrEmptyID)
	}
	if r.Mode != ExecutionModeWard {
		return fmt.Errorf("task %q execution mode %q: %w", r.TaskID, r.Mode, ErrTaskExecutionModeNotWard)
	}
	if err := validateSettingsSetter(r.SetBy, r.SetAt); err != nil {
		return fmt.Errorf("task %q execution mode %w", r.TaskID, err)
	}
	return nil
}

func ResolveExecutionMode(project *ExecutionMode, task *TaskExecutionMode, hasImage bool) (ExecutionMode, error) {
	mode, err := resolveExecutionMode(project, task)
	if err != nil {
		return "", err
	}
	if mode == ExecutionModeWard && !hasImage {
		return "", fmt.Errorf("execution mode %q: %w", mode, ErrWardModeWithoutProjectImage)
	}
	return mode, nil
}

func resolveExecutionMode(project *ExecutionMode, task *TaskExecutionMode) (ExecutionMode, error) {
	if task != nil {
		if err := task.Validate(); err != nil {
			return "", err
		}
		return ExecutionModeWard, nil
	}
	if project == nil {
		return ExecutionModeCordoned, nil
	}
	if err := project.Validate(); err != nil {
		return "", err
	}
	return *project, nil
}
