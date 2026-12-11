package domain

import "time"

type CompleteTaskRequest struct {
	CommandID             string    `json:"command_id"`
	DeviceID              DeviceID  `json:"device_id"`
	TaskID                TaskID    `json:"task_id"`
	ProjectID             ProjectID `json:"project_id"`
	ExpectedSyncEpoch     string    `json:"expected_sync_epoch"`
	ExpectedEntityVersion int64     `json:"expected_entity_version"`
}

func (r CompleteTaskRequest) Validate() error {
	if r.CommandID == "" || r.DeviceID == "" || r.TaskID == "" || r.ProjectID == "" || r.ExpectedSyncEpoch == "" {
		return ErrEmptyID
	}
	if r.ExpectedEntityVersion < 1 {
		return ErrNonPositive
	}
	return nil
}

type CompleteTaskReceipt struct {
	CompleteTaskRequest
	EpisodeOrdinal int               `json:"episode_ordinal"`
	AcceptedAt     time.Time         `json:"accepted_at"`
	Cancellation   *TaskCancellation `json:"cancellation"`
}

func (r CompleteTaskReceipt) Validate() error {
	if err := r.CompleteTaskRequest.Validate(); err != nil {
		return err
	}
	if r.EpisodeOrdinal < 1 {
		return ErrNonPositive
	}
	if err := cancellationTime(r.AcceptedAt); err != nil {
		return err
	}
	if r.Cancellation == nil {
		return nil
	}
	if err := r.Cancellation.Validate(); err != nil {
		return err
	}
	c := r.Cancellation
	if r.TaskID != c.Target.TaskID || r.ProjectID != c.Target.ProjectID || r.ExpectedSyncEpoch != c.SyncEpoch ||
		r.EpisodeOrdinal != c.Target.EpisodeOrdinal {
		return ErrParentKeyMismatch
	}
	return nil
}

func OperatorCompleteSourceID(start TaskLifecycleFact) string {
	return "operator-complete:" + start.SourceID
}
