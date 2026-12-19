package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (w *productionPublicationWorkflow) reviewClass(
	ctx context.Context, runID domain.RunID,
) (domain.RunnerBackendClass, error) {
	class := domain.BackendFreshVMReadOnlyVolumeHandoff
	if w.projectAuthority == nil {
		return class, refuseRetiredClass(class, w.simulatesWard)
	}
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return fmt.Errorf("read run %s for its review class: %w", runID, err)
		}
		project, err := w.projectAuthority(ctx, tx, run.ProjectID)
		if errors.Is(err, ErrProjectSettingsRefused) {
			return productionPublicationRetryableError(fmt.Errorf("project %q authority: %w", run.ProjectID, err))
		}
		if err != nil {
			return fmt.Errorf("project %q authority: %w", run.ProjectID, err)
		}
		if !project.MovedToCordoned {
			return nil
		}
		answer, err := readTaskMode(ctx, tx, run, project)
		if err != nil {
			return nameWardRetirement(err, w.simulatesWard)
		}
		if answer.movedToCordoned && answer.mode == domain.ExecutionModeCordoned {
			class = domain.BackendCordonedHostProcess
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if err := refuseRetiredClass(class, w.simulatesWard); err != nil {
		return "", fmt.Errorf("review class of run %s: %w", runID, err)
	}
	return class, nil
}

func (w *productionPublicationWorkflow) cordonedReviewProof(
	ctx context.Context, class domain.RunnerBackendClass,
) (store.CordonedReviewProof, error) {
	if class != domain.BackendCordonedHostProcess {
		return store.CordonedReviewProof{}, nil
	}
	if w.proveCordonedReview == nil {
		return store.CordonedReviewProof{}, fmt.Errorf("no %s review is composed: %w",
			class, errors.Join(ErrCordonNotConformant, store.ErrBackendNotConformant))
	}
	return w.proveCordonedReview(ctx)
}

func (e *Engine) cordonedReviewProof(context.Context) (store.CordonedReviewProof, error) {
	const class = domain.BackendCordonedHostProcess
	refuse := func(format string, args ...any) (store.CordonedReviewProof, error) {
		return store.CordonedReviewProof{}, fmt.Errorf("%s: %w", fmt.Sprintf(format, args...),
			errors.Join(ErrCordonNotConformant, store.ErrBackendNotConformant))
	}
	if e.admission == nil {
		return refuse("admission is not configured")
	}
	cordon, composed := e.admission.cordons[domain.DaemonHostID]
	if !composed {
		return refuse("no %s backend is composed on the daemon's host", class)
	}
	mode := e.admission.environment.OperatingMode
	floor, err := domain.RequiredCapabilities(mode, class, nil)
	if err != nil {
		return store.CordonedReviewProof{}, err
	}
	declared, err := exec.CheckCapabilities(cordon.backend, floor)
	if err != nil {
		return refuse("the daemon host's %s declaration: %v", class, err)
	}
	proof := store.CordonedReviewProof{OperatingMode: mode, Capabilities: declared.Declared.Snapshot()}
	if mode == domain.ModeUnattended {
		proof.ConfigurationDigest = cordon.configurationDigest
	}
	return proof, nil
}

func (e *Engine) CheckCordonedClass(ctx context.Context) error {
	proof, err := e.cordonedReviewProof(ctx)
	if err != nil {
		return err
	}
	return e.store.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireCordonedClassConformant(ctx, domain.DaemonHostID, proof)
	})
}

func cordonedReviewCoverageRefusal(err error) bool {
	var refusal *AgentAdmissionRefusal
	return errors.As(err, &refusal) && refusal.Refusal.Check == domain.AdmissionCheckAgentLaunchCoverage
}

func cordonedReviewUnproved(err error) bool {
	return errors.Is(err, ErrCordonNotConformant) || store.ConformanceRefusal(err)
}

func reviewLaunchRefusal(err error) bool {
	return errors.Is(err, domain.ErrWardRetired) || cordonedReviewCoverageRefusal(err) || cordonedReviewUnproved(err) ||
		errors.Is(err, domain.ErrCordonedLaunchCap)
}

func reviewHoldWait(reason domain.RunHoldReason) bool {
	return reviewCapacityWait(reason) || reason == domain.HoldCordonedLaunchCap ||
		reason == domain.HoldBackendNotConformant || reason == domain.HoldAdmissionPolicyRefused
}

var reviewHoldCauses = []domain.RunHoldReason{
	domain.HoldUsagePoolExhausted, domain.HoldMachineCapacity, domain.HoldQuotaWindowExhausted,
	domain.HoldUpdateDrain, domain.HoldBlockingSystemHealth, domain.HoldCordonedLaunchCap,
	domain.HoldBackendNotConformant, domain.HoldAdmissionPolicyRefused,
}

const shadowReviewRefusedDiagnosticCode = "shadow_review_refused"

func shadowReviewRefusedItemID(id domain.InvocationID) domain.ItemID {
	return domain.ItemID("shadow-review-refused-" + string(id))
}

func (w *productionPublicationWorkflow) refuseShadowReviewLaunch(
	ctx context.Context, task productionPublicationTask, round int, id domain.InvocationID, cause error,
) (bool, error) {
	if err := w.recordShadowReviewRefused(ctx, task, round, id, cause); err != nil {
		return false, err
	}
	return w.abandonWaitingShadowReview(ctx, task, round, id, &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureConfiguration, Err: cause,
	})
}

func (w *productionPublicationWorkflow) recordShadowReviewRefused(
	ctx context.Context, task productionPublicationTask, round int, id domain.InvocationID, cause error,
) error {
	itemID := shadowReviewRefusedItemID(id)
	runID := task.RunID
	reason := fmt.Sprintf("The shadow review of round %d did not run, because its %s launch was not admitted. ",
		round, domain.BackendCordonedHostProcess)
	if errors.Is(cause, domain.ErrWardRetired) {
		reason = fmt.Sprintf("The shadow review of round %d did not run, because it would start in the ward, "+
			"which is retired. ", round)
	} else if sentence := admissionRefusalSentence(holdDetailFor(cause).refusal); sentence != "" {
		reason += sentence
	} else {
		reason += "The daemon's host has no current proof of that class. "
	}
	reason += "The routed review goes on without it."
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.GetAttentionItem(ctx, itemID); err == nil {
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
		names, err := tx.DisplayNamesFor(ctx, task.ProjectID, subject)
		if err != nil {
			return err
		}
		createdAt := w.attentionCreatedAt()
		advisory := domain.HealthPostureAdvisory
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: itemID, ProjectID: task.ProjectID, Subject: subject,
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
			Reason:            reason,
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic: &domain.HealthDiagnostic{
				Code: shadowReviewRefusedDiagnosticCode, Impairs: domain.ImpairedCapabilityNone,
			},
			Posture: &advisory, ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
			CreatedAt: &createdAt, DisplayNames: names, Status: domain.StatusOpen,
		}, w.operatorRecipes)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	})
}
