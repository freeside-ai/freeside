package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) CountActiveProjectRuns(ctx context.Context, projectID domain.ProjectID) (int, error) {
	if projectID == "" {
		return 0, fmt.Errorf("count active project runs: %w", domain.ErrEmptyID)
	}
	ids, err := tx.projectRunIDs(ctx, projectID)
	if err != nil {
		return 0, fmt.Errorf("count active project runs: %w", err)
	}
	active := 0
	for _, id := range ids {
		observation, err := tx.ObserveRun(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("count active project runs: observe %s: %w", id, err)
		}
		if !domain.ConcludeRun(observation).Final {
			active++
		}
	}
	return active, nil
}

func (tx *ReadTx) projectRunIDs(ctx context.Context, projectID domain.ProjectID) ([]domain.RunID, error) {
	return queryAll(ctx, tx.tx, func(row scanner) (domain.RunID, error) {
		var id string
		err := row.Scan(&id)
		return domain.RunID(id), err
	}, `SELECT id FROM runs WHERE project_id = ? ORDER BY id`, string(projectID))
}
