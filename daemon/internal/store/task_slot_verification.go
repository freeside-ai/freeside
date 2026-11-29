package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// Task slot verifications (migration 0158) hold the operator's setting that
// the host executor's slots verify a task's cordoned candidates (#3628). The
// record helps decide which room runs a candidate's commands, so every read
// re-runs domain.TaskSlotVerification.Validate. The rows are daemon-internal,
// so the writes live on InternalTx.

const setTaskSlotVerificationSQL = `
INSERT INTO task_slot_verifications (task_id, set_by, set_at)
VALUES (?1, ?2, ?3)
ON CONFLICT (task_id) DO UPDATE SET set_by = excluded.set_by, set_at = excluded.set_at`

// SetTaskSlotVerification stores the task's setting, replacing any earlier
// one. It refuses a setting Validate refuses, a task that doesn't exist
// (ErrNotFound), and a task whose project has no project image
// (domain.ErrSlotVerificationWithoutProjectImage): its settings hold a
// recipe_binding, and it has no slot. A binding set after the setting isn't
// caught here; engine.candidateRoute ignores the setting then.
func (tx *InternalTx) SetTaskSlotVerification(ctx context.Context, setting domain.TaskSlotVerification) error {
	if err := setting.Validate(); err != nil {
		return fmt.Errorf("set task slot verification: %w", err)
	}
	task, err := tx.GetTask(ctx, setting.TaskID)
	if err != nil {
		return fmt.Errorf("set task %q slot verification: %w", setting.TaskID, err)
	}
	settings, err := tx.ProjectSettingsRecord(ctx, task.ProjectID)
	if err != nil {
		return fmt.Errorf("set task %q slot verification: %w", setting.TaskID, err)
	}
	binding, err := settings.RecipeBinding()
	if err != nil {
		return fmt.Errorf("set task %q slot verification: %w", setting.TaskID, err)
	}
	if binding != nil {
		return fmt.Errorf("set task %q slot verification: project %q: %w",
			setting.TaskID, task.ProjectID, domain.ErrSlotVerificationWithoutProjectImage)
	}
	if _, err := tx.tx.ExecContext(ctx, setTaskSlotVerificationSQL, setting.TaskID,
		setting.SetBy, formatTime(setting.SetAt)); err != nil {
		return fmt.Errorf("set task %q slot verification: %w", setting.TaskID, err)
	}
	return nil
}

// ClearTaskSlotVerification removes the task's setting and reports whether
// it had one. It refuses a task that doesn't exist (ErrNotFound).
func (tx *InternalTx) ClearTaskSlotVerification(ctx context.Context, task domain.TaskID) (bool, error) {
	if _, err := tx.GetTask(ctx, task); err != nil {
		return false, fmt.Errorf("clear task %q slot verification: %w", task, err)
	}
	result, err := tx.tx.ExecContext(ctx, `DELETE FROM task_slot_verifications WHERE task_id = ?`, task)
	if err != nil {
		return false, fmt.Errorf("clear task %q slot verification: %w", task, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clear task %q slot verification: %w", task, err)
	}
	return removed > 0, nil
}

// TaskSlotVerification returns the task's setting, or nil when it has none.
// A stored row that fails validation fails the read.
func (tx *ReadTx) TaskSlotVerification(ctx context.Context, task domain.TaskID) (*domain.TaskSlotVerification, error) {
	var id, setBy, setAt string
	err := tx.tx.QueryRowContext(ctx,
		`SELECT task_id, set_by, set_at FROM task_slot_verifications WHERE task_id = ?`, task).Scan(&id, &setBy, &setAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get task %q slot verification: %w", task, err)
	}
	at, err := parseTime(setAt)
	if err != nil {
		return nil, fmt.Errorf("task %q slot verification set_at: %w", task, err)
	}
	setting := domain.TaskSlotVerification{TaskID: domain.TaskID(id), SetBy: setBy, SetAt: at}
	if err := setting.Validate(); err != nil {
		return nil, fmt.Errorf("get task %q slot verification: %w", task, err)
	}
	return &setting, nil
}
