package daemoncompose

import (
	"context"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func LegacyOpenTasks(ctx context.Context, tx *store.ReadTx) (map[domain.AuthIdentityID][]domain.Task, error) {
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return nil, err
	}
	owned := map[domain.AuthIdentityID][]domain.Task{}
	for _, task := range tasks {
		if task.Value.DisplayLifecycle(nil) != nil {
			continue
		}
		runs, err := tx.TaskRunIDs(ctx, task.Value.ID)
		if err != nil {
			return nil, err
		}
		for _, run := range slices.Backward(runs) {
			admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, run)
			if err != nil {
				return nil, err
			}
			if len(admissions) == 0 {
				continue
			}
			newest := admissions[len(admissions)-1]
			if newest.AgentBinding == nil && newest.AuthIdentityID != nil {
				owned[*newest.AuthIdentityID] = append(owned[*newest.AuthIdentityID], task.Value)
			}
			break
		}
	}
	return owned, nil
}
