package domain

import (
	"errors"
	"fmt"
	"strings"
)

var (
	ErrInvalidTaskSubmissionOrigin  = errors.New("invalid task submission origin")
	ErrTaskSubmissionOriginMismatch = errors.New("task submission device does not match its origin")
)

type TaskSubmissionOrigin string

const (
	TaskSubmissionOriginDevice TaskSubmissionOrigin = "device"
	TaskSubmissionOriginDaemon TaskSubmissionOrigin = "daemon"
)

var AllTaskSubmissionOrigins = []TaskSubmissionOrigin{TaskSubmissionOriginDevice, TaskSubmissionOriginDaemon}

func (o TaskSubmissionOrigin) valid() bool {
	switch o {
	case TaskSubmissionOriginDevice, TaskSubmissionOriginDaemon:
		return true
	default:
		return false
	}
}

func ImageUpkeepSubmissionIdentity(refusalID Digest) string {
	return imageUpkeepSubmissionPrefix + string(refusalID)
}

type TaskSubmission struct {
	CommandID          string               `json:"command_id"`
	Origin             TaskSubmissionOrigin `json:"origin"`
	DeviceID           *DeviceID            `json:"device_id"`
	ProjectID          ProjectID            `json:"project_id"`
	SourceDigest       Digest               `json:"source_digest"`
	TaskID             TaskID               `json:"task_id"`
	SpecificationRunID RunID                `json:"specification_run_id"`
	Name               DisplayName          `json:"name"`
	TaskLines          []TaskLineChoice     `json:"task_lines,omitempty"`
}

func (s TaskSubmission) Validate() error {
	if s.CommandID == "" {
		return fmt.Errorf("task submission command_id: %w", ErrEmptyID)
	}
	if !s.Origin.valid() {
		return fmt.Errorf("task submission %s origin %q: %w", s.CommandID, s.Origin, ErrInvalidTaskSubmissionOrigin)
	}
	if (s.Origin == TaskSubmissionOriginDevice) != (s.DeviceID != nil) {
		return fmt.Errorf("task submission %s origin %q: %w", s.CommandID, s.Origin, ErrTaskSubmissionOriginMismatch)
	}
	if s.Origin == TaskSubmissionOriginDevice && strings.HasPrefix(s.CommandID, "daemon:") {
		return fmt.Errorf("task submission %s uses the daemon namespace: %w", s.CommandID, ErrTaskSubmissionOriginMismatch)
	}
	if s.DeviceID != nil && *s.DeviceID == "" {
		return fmt.Errorf("task submission %s device_id: %w", s.CommandID, ErrEmptyID)
	}
	if s.ProjectID == "" {
		return fmt.Errorf("task submission %s project_id: %w", s.CommandID, ErrEmptyID)
	}
	if s.TaskID == "" {
		return fmt.Errorf("task submission %s task_id: %w", s.CommandID, ErrEmptyID)
	}
	if s.SpecificationRunID == "" {
		return fmt.Errorf("task submission %s specification_run_id: %w", s.CommandID, ErrEmptyID)
	}
	if !isSHA256Digest(string(s.SourceDigest)) {
		return fmt.Errorf("task submission %s source_digest %q: %w", s.CommandID, s.SourceDigest, ErrInvalidDigest)
	}
	if err := s.Name.Validate(); err != nil {
		return fmt.Errorf("task submission %s name: %w", s.CommandID, err)
	}
	if err := ValidateRecordedTaskLines(s.TaskLines); err != nil {
		return fmt.Errorf("task submission %s: %w", s.CommandID, err)
	}
	return nil
}

func (s *TaskSubmission) CanonicalizeStoredRow() {
	if s.Origin == "" {
		s.Origin = TaskSubmissionOriginDevice
	}
}
