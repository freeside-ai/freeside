package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const setTaskExecutionModeSQL = `
INSERT INTO task_execution_modes (task_id, mode, set_by, set_at)
VALUES (?1, ?2, ?3, ?4)
ON CONFLICT (task_id) DO UPDATE SET mode = excluded.mode, set_by = excluded.set_by, set_at = excluded.set_at`

func (tx *InternalTx) SetTaskExecutionMode(ctx context.Context, setting domain.TaskExecutionMode) error {
	if err := setting.Validate(); err != nil {
		return fmt.Errorf("set task execution mode: %w", err)
	}
	task, err := tx.GetTask(ctx, setting.TaskID)
	if err != nil {
		return fmt.Errorf("set task %q execution mode: %w", setting.TaskID, err)
	}
	settings, err := tx.ProjectSettingsRecord(ctx, task.ProjectID)
	if err != nil {
		return fmt.Errorf("set task %q execution mode: %w", setting.TaskID, err)
	}
	binding, err := settings.RecipeBinding()
	if err != nil {
		return fmt.Errorf("set task %q execution mode: %w", setting.TaskID, err)
	}
	if binding != nil {
		return fmt.Errorf("set task %q execution mode %q: project %q: %w",
			setting.TaskID, setting.Mode, task.ProjectID, domain.ErrWardModeWithoutProjectImage)
	}
	if _, err := tx.tx.ExecContext(ctx, setTaskExecutionModeSQL, setting.TaskID, setting.Mode,
		setting.SetBy, formatTime(setting.SetAt)); err != nil {
		return fmt.Errorf("set task %q execution mode: %w", setting.TaskID, err)
	}
	return nil
}

func (tx *InternalTx) ClearTaskExecutionMode(ctx context.Context, task domain.TaskID) (bool, error) {
	if _, err := tx.GetTask(ctx, task); err != nil {
		return false, fmt.Errorf("clear task %q execution mode: %w", task, err)
	}
	result, err := tx.tx.ExecContext(ctx, `DELETE FROM task_execution_modes WHERE task_id = ?`, task)
	if err != nil {
		return false, fmt.Errorf("clear task %q execution mode: %w", task, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clear task %q execution mode: %w", task, err)
	}
	return removed > 0, nil
}

func (tx *ReadTx) TaskExecutionMode(ctx context.Context, task domain.TaskID) (*domain.TaskExecutionMode, error) {
	var id, mode, setBy, setAt string
	err := tx.tx.QueryRowContext(ctx,
		`SELECT task_id, mode, set_by, set_at FROM task_execution_modes WHERE task_id = ?`, task).
		Scan(&id, &mode, &setBy, &setAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get task %q execution mode: %w", task, err)
	}
	at, err := parseTime(setAt)
	if err != nil {
		return nil, fmt.Errorf("task %q execution mode set_at: %w", task, err)
	}
	setting := domain.TaskExecutionMode{
		TaskID: domain.TaskID(id), Mode: domain.ExecutionMode(mode), SetBy: setBy, SetAt: at,
	}
	if err := setting.Validate(); err != nil {
		return nil, fmt.Errorf("get task %q execution mode: %w", task, err)
	}
	return &setting, nil
}
