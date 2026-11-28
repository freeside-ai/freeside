package daemoncompose

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// stageStopDriver is what a task Stop needs of the production stage driver.
type stageStopDriver interface {
	CancelAndConfirm(context.Context, domain.InvocationID) error
	ProveNeverLaunched(context.Context, domain.InvocationID) error
}

// stopStageAttempt stops one recorded attempt and decides which proof stands
// in for its terminal result when the driver holds no intent for it. Its nil
// error with no reason confirms a task Stop's child, so it is a Tier A gate.
//
// Any answer but exec.ErrUnknownInvocation is the driver's own and is returned
// unchanged, so an invocation that launched always needs the runtime's proof.
// For an unknown one, the admission the store recorded names the class it
// would have run under. It is read without re-applying current admission
// policy, which a Stop must not depend on. Only the warded class has a
// never-launched proof, and it is matched positively: every other class, and
// an attempt with no admission, gets a reason, which settles the Stop instead
// of confirming or retrying it. A failed read is an error, never a reason.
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

// proveUnlaunchedAttempt is stopStageAttempt's decision by class. The switch
// omits default, so a new class has to decide its proof here.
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
