package engine

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (e *Engine) unstartedLaunch(
	ctx context.Context, invocation domain.InvocationID,
) (*domain.ExecutionAdmission, error) {
	var admission domain.ExecutionAdmission
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, invocation)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return nil, err
	}
	if admission.InvocationID == "" {
		return nil, nil
	}
	if _, err := e.driver.Inspect(ctx, invocation); !errors.Is(err, exec.ErrUnknownInvocation) {
		return nil, nil
	}
	return &admission, nil
}
