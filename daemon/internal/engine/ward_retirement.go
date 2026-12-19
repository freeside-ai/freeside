package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type WardSimulator interface{ SimulatesWard() }

func WithSimulatedWard() Option {
	return func(e *Engine) error {
		if _, simulated := e.driver.(WardSimulator); !simulated {
			return errors.New("with simulated ward: the stage driver starts real runners")
		}
		e.simulatesWard = true
		return nil
	}
}

func refuseRetiredClass(class domain.RunnerBackendClass, simulatesWard bool) error {
	if class.RunsUnderCordon() || simulatesWard {
		return nil
	}
	if class == "" {
		class = domain.BackendFreshVMReadOnlyVolumeHandoff
	}
	return fmt.Errorf("a new launch resolves to runner class %s: %w", class, domain.ErrWardRetired)
}

func nameWardRetirement(err error, simulatesWard bool) error {
	if simulatesWard || !errors.Is(err, domain.ErrWardModeWithoutProjectImage) {
		return err
	}
	return errors.Join(domain.ErrWardRetired, err)
}

func (e *Engine) refuseRecordedWardLaunch(
	ctx context.Context, invocationID domain.InvocationID,
) (reserved bool, err error) {
	if e.simulatesWard {
		return false, nil
	}
	var admission domain.ExecutionAdmission
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, invocationID)
		return err
	}); errors.Is(err, store.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("read admission of invocation %q: %w", invocationID, err)
	}
	retired := refuseRetiredClass(domain.RunnerBackendClass(admission.Backend), e.simulatesWard)
	if retired == nil {
		return false, nil
	}
	if _, err := e.driver.Inspect(ctx, invocationID); !errors.Is(err, exec.ErrUnknownInvocation) {
		return false, nil
	}
	return admission.AuthIdentityID != nil, fmt.Errorf("invocation %q never started: %w", invocationID, retired)
}

func (w *productionPublicationWorkflow) refuseRecordedWardReview(
	ctx context.Context, admission domain.ReviewAdmission,
) error {
	retired := refuseRetiredClass(admission.Class(), w.simulatesWard)
	if retired == nil {
		return nil
	}
	source := w.reviewSource
	if admission.Role == domain.RoleShadowReviewer {
		source = w.shadowReviewSource
	}
	if source == nil {
		return nil
	}
	_, err := source.Inspect(ctx, admission.InvocationID)
	if !errors.Is(err, exec.ErrUnknownInvocation) && !errors.Is(err, domain.ErrWardRetired) {
		return nil
	}
	if admission.Role == domain.RoleReviewer {
		if err := w.releaseRoutedReviewSlot(ctx, admission.InvocationID); err != nil {
			return err
		}
	}
	return fmt.Errorf("review %q never started: %w", admission.InvocationID, retired)
}

func (w *productionPublicationWorkflow) releaseRoutedReviewSlot(
	ctx context.Context, id domain.InvocationID,
) error {
	var released bool
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		released, err = tx.ReviewSlotReleased(ctx, id)
		return err
	}); err != nil || released {
		return err
	}
	return w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseReviewSlot(ctx, id, w.now().UTC())
	})
}
