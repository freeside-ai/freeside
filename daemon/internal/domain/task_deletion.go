package domain

import "time"

type DeleteTaskRequest struct {
	CommandID             string    `json:"command_id"`
	DeviceID              DeviceID  `json:"device_id"`
	TaskID                TaskID    `json:"task_id"`
	ProjectID             ProjectID `json:"project_id"`
	ExpectedSyncEpoch     string    `json:"expected_sync_epoch"`
	ExpectedEntityVersion int64     `json:"expected_entity_version"`
}

func (r DeleteTaskRequest) Validate() error {
	if r.CommandID == "" || r.DeviceID == "" || r.TaskID == "" || r.ProjectID == "" || r.ExpectedSyncEpoch == "" {
		return ErrEmptyID
	}
	if r.ExpectedEntityVersion < 1 {
		return ErrNonPositive
	}
	return nil
}

type DeleteTaskReceipt struct {
	DeleteTaskRequest
	CancellationRequestID *string `json:"cancellation_request_id"`
}

func (r DeleteTaskReceipt) Validate() error {
	if err := r.DeleteTaskRequest.Validate(); err != nil {
		return err
	}
	if r.CancellationRequestID != nil && *r.CancellationRequestID == "" {
		return ErrEmptyID
	}
	return nil
}

type TaskDeletion struct {
	TaskID    TaskID    `json:"task_id"`
	CommandID string    `json:"command_id"`
	DeletedAt time.Time `json:"deleted_at"`
}

func (d TaskDeletion) Validate() error {
	if d.TaskID == "" || d.CommandID == "" {
		return ErrEmptyID
	}
	if d.DeletedAt.IsZero() {
		return ErrMissingTimestamp
	}
	if d.DeletedAt.Location() != time.UTC {
		return ErrTimestampNotUTC
	}
	return nil
}
