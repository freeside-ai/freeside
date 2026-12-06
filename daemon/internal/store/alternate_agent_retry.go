package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const alternateAgentRetryColumns = `id, task_id, command_id, recorded_at, body`

func (tx *WriteTx) RecordAlternateAgentRetry(ctx context.Context, record domain.AlternateAgentRetry) error {
	if err := record.Validate(); err != nil {
		return fmt.Errorf("record alternate agent retry: %w", err)
	}
	existing, err := tx.GetAlternateAgentRetry(ctx, record.ID)
	if err == nil {
		if reflect.DeepEqual(existing, record) {
			return nil
		}
		return fmt.Errorf("record alternate agent retry %s: %w", record.ID, ErrImmutableConflict)
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	body, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("record alternate agent retry %s: %w", record.ID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO alternate_agent_retries (`+alternateAgentRetryColumns+`)
		VALUES (?, ?, ?, ?, ?)`,
		record.ID, record.TaskID, record.CommandID, formatTime(record.RecordedAt), string(body)); err != nil {
		return fmt.Errorf("record alternate agent retry %s: %w", record.ID, err)
	}
	return nil
}

func (tx *ReadTx) GetAlternateAgentRetry(ctx context.Context, id domain.Digest) (domain.AlternateAgentRetry, error) {
	record, err := scanAlternateAgentRetry(tx.tx.QueryRowContext(ctx,
		`SELECT `+alternateAgentRetryColumns+` FROM alternate_agent_retries WHERE id = ?`, id))
	if err != nil {
		return domain.AlternateAgentRetry{}, fmt.Errorf("alternate agent retry %q: %w", id, notFoundOr(err))
	}
	if record.ID != id {
		return domain.AlternateAgentRetry{}, fmt.Errorf("alternate agent retry %q: %w", id, errRowInconsistent)
	}
	return record, nil
}

func (tx *ReadTx) GetAlternateAgentRetryByCommand(ctx context.Context, commandID string) (domain.AlternateAgentRetry, error) {
	record, err := scanAlternateAgentRetry(tx.tx.QueryRowContext(ctx,
		`SELECT `+alternateAgentRetryColumns+` FROM alternate_agent_retries WHERE command_id = ?`, commandID))
	if err != nil {
		return domain.AlternateAgentRetry{}, fmt.Errorf("alternate agent retry for command %q: %w", commandID, notFoundOr(err))
	}
	if record.CommandID != commandID {
		return domain.AlternateAgentRetry{}, fmt.Errorf("alternate agent retry for command %q: %w", commandID, errRowInconsistent)
	}
	return record, nil
}

func scanAlternateAgentRetry(row scanner) (domain.AlternateAgentRetry, error) {
	var id, taskID, commandID, recordedAt, body string
	if err := row.Scan(&id, &taskID, &commandID, &recordedAt, &body); err != nil {
		return domain.AlternateAgentRetry{}, err
	}
	var record domain.AlternateAgentRetry
	if err := json.Unmarshal([]byte(body), &record); err != nil {
		return domain.AlternateAgentRetry{}, errRowInconsistent
	}
	if record.Validate() != nil || string(record.ID) != id || string(record.TaskID) != taskID ||
		record.CommandID != commandID || formatTime(record.RecordedAt) != recordedAt {
		return domain.AlternateAgentRetry{}, errRowInconsistent
	}
	return record, nil
}

func (tx *WriteTx) RecordAlternateAgentMoveLines(
	ctx context.Context, record domain.AlternateAgentRetry, inputs []domain.TaskLineInput,
) ([]domain.TaskLine, error) {
	stored, err := tx.GetAlternateAgentRetry(ctx, record.ID)
	if err != nil {
		return nil, fmt.Errorf("record alternate agent move lines: %w", err)
	}
	if !reflect.DeepEqual(stored, record) || !record.ParkedMove() || record.Selection == nil {
		return nil, fmt.Errorf("record alternate agent move lines %s: not the stored parked move: %w",
			record.ID, domain.ErrTaskLineInconsistent)
	}
	if !slices.ContainsFunc(inputs, func(in domain.TaskLineInput) bool {
		return in.Role == record.Role && in.Selection != nil && *in.Selection == *record.Selection && !in.Cleared
	}) {
		return nil, fmt.Errorf("record alternate agent move lines %s: no line moves %s to its selection: %w",
			record.ID, record.Role, domain.ErrTaskLineInconsistent)
	}
	lines := make([]domain.TaskLine, 0, len(inputs))
	for _, in := range inputs {
		if in.Source != domain.TaskLineSourceAlternateAgentMove || in.TaskID != record.TaskID ||
			in.SetBy != string(record.ID) {
			return nil, fmt.Errorf("record alternate agent move lines %s: a %s line of task %q set by %q: %w",
				record.ID, in.Source, in.TaskID, in.SetBy, domain.ErrTaskLineInconsistent)
		}
		line, err := tx.AppendTaskLine(ctx, in, record.RecordedAt)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	task, err := tx.GetTask(ctx, record.TaskID)
	if err != nil {
		return nil, fmt.Errorf("record alternate agent move lines %s: %w", record.ID, err)
	}
	if err := tx.updateTask(ctx, task); err != nil {
		return nil, fmt.Errorf("record alternate agent move lines %s: %w", record.ID, err)
	}
	return lines, nil
}
