package daemoncompose

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func ConvergeStoredState(
	ctx context.Context, st *store.Store, execution ExecutionState, detail string, leftOut []LeftOutProject,
	now func() time.Time, logger *slog.Logger,
) error {
	if err := convergeExecutionConfiguration(ctx, st, execution, detail, now); err != nil {
		return &StoredStateError{Step: "report execution configuration", Err: err}
	}
	if err := convergeLeftOutProjects(ctx, st, execution, leftOut, now); err != nil {
		return &StoredStateError{Step: "report projects left out", Err: err}
	}
	if err := concludeInvocationStallNotices(ctx, st); err != nil {
		return &StoredStateError{Step: "conclude stale invocation stall notices", Err: err}
	}
	if err := reconcileWorkUnitCompletionMilestones(ctx, st, logger); err != nil {
		return &StoredStateError{Step: "reconcile work-unit completion milestones", Err: err, bare: true}
	}
	return nil
}

type StoredStateError struct {
	Step string
	Err  error
	bare bool
}

func (e *StoredStateError) Error() string {
	if e.bare {
		return e.Err.Error()
	}
	return fmt.Sprintf("%s: %v", e.Step, e.Err)
}

func (e *StoredStateError) Unwrap() error { return e.Err }
