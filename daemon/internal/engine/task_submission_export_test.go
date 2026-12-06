package engine

import (
	"context"

	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type V1TaskSubmitter struct{ *TaskSubmitter }

func (s V1TaskSubmitter) SubmitTask(ctx context.Context, tx *store.WriteTx, in signet.TaskSubmissionInput) (signet.TaskSubmissionResult, error) {
	return s.submit(ctx, tx, in, clientPublicationRecipeV1)
}
