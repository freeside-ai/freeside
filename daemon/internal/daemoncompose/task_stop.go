package daemoncompose

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type stageStopDriver interface {
	CancelAndConfirm(context.Context, domain.InvocationID) error
	ProveNeverLaunched(context.Context, domain.InvocationID) error
}

func stopStageAttempt(
	ctx context.Context, st *store.Store, driver stageStopDriver, id domain.InvocationID,
) (reason string, err error) {
	if err := driver.CancelAndConfirm(ctx, id); !errors.Is(err, exec.ErrUnknownInvocation) {
		return "", err
	}
	var admission domain.ExecutionAdmission
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Sprintf("invocation %s has no stage intent and no admission record", id), nil
	case err != nil:
		return "", fmt.Errorf("invocation %s has no stage intent; read its admission: %w", id, err)
	}
	return proveUnlaunchedAttempt(ctx, driver, id, domain.RunnerBackendClass(admission.Backend))
}

func proveUnlaunchedAttempt(
	ctx context.Context, driver stageStopDriver, id domain.InvocationID, class domain.RunnerBackendClass,
) (reason string, err error) {
	switch class {
	case domain.BackendFreshVMReadOnlyVolumeHandoff:
		return "", driver.ProveNeverLaunched(ctx, id)
	case domain.BackendCordonedHostProcess,
		domain.BackendUncordonedSimulatorHostProcess,
		domain.BackendUncordonedDesktopHostProcess,
		domain.BackendUncordonedSimulatorDesktopHostProcess,
		domain.BackendCredentialFreeHostVerification:
		return fmt.Sprintf("invocation %s has no stage intent, and runner class %s has no never-launched proof", id, class), nil
	}
	return fmt.Sprintf("invocation %s has no stage intent, and its runner class %q is unknown", id, class), nil
}
