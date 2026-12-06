package domain

import (
	"fmt"
	"time"
)

func ValidateWriterClass(class RunnerBackendClass) error {
	switch class {
	case BackendCordonedHostProcess, BackendFreshVMReadOnlyVolumeHandoff:
		return nil
	case BackendCredentialFreeHostVerification, BackendUncordonedSimulatorHostProcess,
		BackendUncordonedDesktopHostProcess, BackendUncordonedSimulatorDesktopHostProcess:
	}
	return fmt.Errorf("writer class %q: %w", class, ErrInvalidWriterClass)
}

type TaskWriterClass struct {
	TaskID TaskID             `json:"task_id"`
	Class  RunnerBackendClass `json:"class"`
	SetBy  string             `json:"set_by"`
	SetAt  time.Time          `json:"set_at"`
}

func (r TaskWriterClass) Validate() error {
	if r.TaskID == "" {
		return fmt.Errorf("task writer class task id: %w", ErrEmptyID)
	}
	if r.Class != BackendFreshVMReadOnlyVolumeHandoff {
		return fmt.Errorf("task %q writer class %q: %w", r.TaskID, r.Class, ErrTaskWriterClassNotWarded)
	}
	if err := validateSettingsSetter(r.SetBy, r.SetAt); err != nil {
		return fmt.Errorf("task %q writer class %w", r.TaskID, err)
	}
	return nil
}

func ResolveWriterClass(project *RunnerBackendClass, task *TaskWriterClass, hasImage bool) (RunnerBackendClass, error) {
	class, err := resolveWriterClass(project, task)
	if err != nil {
		return "", err
	}
	if class == BackendFreshVMReadOnlyVolumeHandoff && !hasImage {
		return "", fmt.Errorf("writer class %q: %w", class, ErrWardedWithoutProjectImage)
	}
	return class, nil
}

func resolveWriterClass(project *RunnerBackendClass, task *TaskWriterClass) (RunnerBackendClass, error) {
	if task != nil {
		if err := task.Validate(); err != nil {
			return "", err
		}
		return BackendFreshVMReadOnlyVolumeHandoff, nil
	}
	if project == nil {
		return BackendCordonedHostProcess, nil
	}
	if err := ValidateWriterClass(*project); err != nil {
		return "", err
	}
	return *project, nil
}
