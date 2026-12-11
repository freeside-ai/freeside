package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const recordProjectCordonedModeSQL = `
INSERT INTO project_cordoned_modes (project_id, moved_at, waiting_on)
VALUES (?1, ?2, ?3)
ON CONFLICT (project_id) DO UPDATE SET moved_at = excluded.moved_at, waiting_on = excluded.waiting_on
WHERE project_cordoned_modes.moved_at IS NULL`

func (tx *InternalTx) RecordProjectCordonedMode(ctx context.Context, mode domain.ProjectCordonedMode) error {
	if err := mode.Validate(); err != nil {
		return fmt.Errorf("record project cordoned mode: %w", err)
	}
	var movedAt sql.NullString
	if mode.MovedAt != nil {
		movedAt = sql.NullString{String: formatTime(*mode.MovedAt), Valid: true}
	}
	if _, err := tx.tx.ExecContext(ctx, recordProjectCordonedModeSQL,
		mode.ProjectID, movedAt, mode.WaitingOn); err != nil {
		return fmt.Errorf("record project %q cordoned mode: %w", mode.ProjectID, err)
	}
	return nil
}

func (tx *ReadTx) ProjectCordonedMode(
	ctx context.Context, project domain.ProjectID,
) (domain.ProjectCordonedMode, bool, error) {
	var (
		id        string
		movedAt   sql.NullString
		waitingOn string
	)
	err := tx.tx.QueryRowContext(ctx,
		`SELECT project_id, moved_at, waiting_on FROM project_cordoned_modes WHERE project_id = ?`, project).
		Scan(&id, &movedAt, &waitingOn)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ProjectCordonedMode{}, false, nil
	}
	if err != nil {
		return domain.ProjectCordonedMode{}, false, fmt.Errorf("get project %q cordoned mode: %w", project, err)
	}
	mode := domain.ProjectCordonedMode{ProjectID: domain.ProjectID(id), WaitingOn: waitingOn}
	if movedAt.Valid {
		at, err := parseTime(movedAt.String)
		if err != nil {
			return domain.ProjectCordonedMode{}, false, fmt.Errorf("project %q cordoned mode moved_at: %w", project, err)
		}
		mode.MovedAt = &at
	}
	if err := mode.Validate(); err != nil {
		return domain.ProjectCordonedMode{}, false, fmt.Errorf("get project %q cordoned mode: %w", project, err)
	}
	return mode, true, nil
}
