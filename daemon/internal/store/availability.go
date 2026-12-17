package store

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) ListUnattendedOperationTransitions(
	ctx context.Context,
) ([]domain.UnattendedOperationTransition, error) {
	transitions, err := queryAll(ctx, tx.tx, scanUnattendedOperationTransition, `
SELECT state, command_id, reason, occurred_at
FROM unattended_operation_transitions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list unattended operation transitions: %w", err)
	}
	for _, transition := range transitions {
		if err := tx.requireTransitionCommand(ctx, transition); err != nil {
			return nil, fmt.Errorf("list unattended operation transitions: %w", err)
		}
	}
	return transitions, nil
}

func (tx *ReadTx) ListUpdateDrainTransitions(ctx context.Context) ([]domain.UpdateDrainTransition, error) {
	transitions, err := queryAll(ctx, tx.tx, scanUpdateDrainTransition, `
SELECT state, build, forced, occurred_at
FROM update_drain_transitions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list update drain transitions: %w", err)
	}
	return transitions, nil
}

func (tx *ReadTx) OperatorConfigurationTimes(ctx context.Context) ([]time.Time, error) {
	times, err := queryAll(ctx, tx.tx, func(row scanner) (time.Time, error) {
		var at string
		if err := row.Scan(&at); err != nil {
			return time.Time{}, err
		}
		return parseTime(at)
	}, `
SELECT activated_at AS at FROM trust_profile_activations
UNION SELECT set_at FROM project_settings_revisions
UNION SELECT recorded_at FROM client_enrollment_generations
UNION SELECT occurred_at FROM codex_reenrollment_recovery_transitions
ORDER BY at`)
	if err != nil {
		return nil, fmt.Errorf("operator configuration times: %w", err)
	}
	return times, nil
}

func (tx *ReadTx) ListRunExecutionAdmissionHistory(
	ctx context.Context, runID domain.RunID,
) ([]domain.ExecutionAdmission, error) {
	current, err := tx.ListRunExecutionAdmissionRecords(ctx, runID)
	if err != nil {
		return nil, err
	}
	var history []domain.ExecutionAdmission
	for _, admission := range current {
		superseded, err := tx.ListSupersededExecutionAdmissions(ctx, admission.InvocationID)
		if err != nil {
			return nil, err
		}
		history = append(append(history, superseded...), admission)
	}
	return history, nil
}

func (tx *ReadTx) SubmittedTaskIDs(ctx context.Context) (map[domain.TaskID]bool, error) {
	ids, err := queryAll(ctx, tx.tx, func(row scanner) (domain.TaskID, error) {
		var id string
		err := row.Scan(&id)
		return domain.TaskID(id), err
	}, `SELECT DISTINCT task_id FROM task_submission_commands`)
	if err != nil {
		return nil, fmt.Errorf("submitted task ids: %w", err)
	}
	out := make(map[domain.TaskID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
