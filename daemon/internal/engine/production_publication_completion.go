package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (w *productionPublicationWorkflow) hasQueuedCompletion(
	ctx context.Context,
	run domain.Run,
	invocationID domain.InvocationID,
) (bool, error) {
	var entry store.QueueEntry
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = productionTaskForInvocation(ctx, tx, run.ID, invocationID)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return false, releaseProductionQuarantine(
			ctx, w.store, w.attention, productionTaskQuarantinePrefix, run.ID)
	}
	if err != nil {
		return false, err
	}
	task, err := decodeProductionPublicationTask(entry)
	if err != nil {
		if holdErr := w.holdUnreadableTask(ctx, run, err); holdErr != nil {
			return false, holdErr
		}
		return true, nil
	}
	if task.RunID != run.ID || task.ProjectID != run.ProjectID {
		return false, fmt.Errorf("queued production completion disagrees with run: %w",
			domain.ErrParentKeyMismatch)
	}
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error { return authenticateTaskSuccessor(ctx, tx, task) }); err != nil {
		return false, err
	}
	if task.ProducingInvocationID != invocationID {
		currentRound, currentIsRemediation := remediationRoundForInvocation(
			run.ID, task.ProducingInvocationID)
		priorRound, priorIsRemediation := remediationRoundForInvocation(run.ID, invocationID)
		priorIsInitial := invocationID == productionInvocationID(run.ID)
		priorIsPrePublicationFeedback := task.Successor == nil &&
			domain.HasOperatorFeedbackInvocationPrefix(invocationID)
		priorIsFeedback := (task.Successor != nil && invocationID == task.Successor.FeedbackInvocationID) ||
			priorIsPrePublicationFeedback
		if currentIsRemediation && (priorIsInitial || priorIsFeedback || priorIsRemediation && priorRound < currentRound) {
			var (
				admission domain.ExecutionAdmission
				exported  domain.ExecutionExport
			)
			if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
				if priorIsPrePublicationFeedback {
					if err := authenticatePrePublicationFeedbackProducer(
						ctx, tx, run.ID, invocationID, task.Publication,
					); err != nil {
						return err
					}
				}
				var err error
				admission, err = tx.GetExecutionAdmissionRecord(ctx, invocationID)
				if err != nil {
					return err
				}
				exported, err = tx.GetExecutionExportRecord(ctx, invocationID)
				return err
			}); err != nil {
				return false, err
			}
			stage, ok := productionStageForInvocation(run, invocationID)
			if !ok || admission.RunID != run.ID || admission.StageID != stage.ID ||
				exported.InvocationID != invocationID || exported.ObservedBaseSHA != task.Replay.ObservedBaseSHA {
				return false, domain.ErrParentKeyMismatch
			}
			return true, nil
		}
		round, remediation := remediationRoundForInvocation(run.ID, invocationID)
		if !remediation {
			return false, fmt.Errorf("queued production completion disagrees with run: %w",
				domain.ErrParentKeyMismatch)
		}
		var requestEntry store.QueueEntry
		if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			requestEntry, err = tx.GetOutbox(ctx, string(invocationID))
			return err
		}); err != nil {
			return false, err
		}
		request, err := decodeRemediationRequest(requestEntry)
		if err != nil || request.Round != round || task.HeadSHA != request.HeadSHA {
			return false, errors.Join(err, domain.ErrParentKeyMismatch)
		}
		feedbackProducer := (task.Successor != nil && task.ProducingInvocationID == task.Successor.FeedbackInvocationID) ||
			(task.Successor == nil && domain.HasOperatorFeedbackInvocationPrefix(task.ProducingInvocationID))
		if priorRound, prior := remediationRoundForInvocation(run.ID, task.ProducingInvocationID); !feedbackProducer && task.ProducingInvocationID != productionInvocationID(run.ID) && (!prior || priorRound >= round) {
			return false, domain.ErrImmutableTransition
		}
		return false, nil
	}
	if entry.Dispatched() {
		recorded, err := w.hasRecordedTerminal(ctx, invocationID)
		if err != nil {
			return false, err
		}
		if !recorded {
			retired, err := w.retiredByHandoffConflict(ctx, task)
			if err != nil {
				return false, err
			}
			if !retired {
				return false, fmt.Errorf("production publication task dispatched without a terminal record: %w",
					domain.ErrImmutableTransition)
			}
		}
	}
	return true, releaseProductionQuarantine(
		ctx, w.store, w.attention, productionTaskQuarantinePrefix, run.ID)
}

func (w *productionPublicationWorkflow) retiredByHandoffConflict(
	ctx context.Context, task productionPublicationTask,
) (bool, error) {
	retired := false
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		chain, err := tx.PublicationSuccessorChain(ctx, task.RunID)
		for _, sealed := range chain {
			retired = retired || (sealed.RemediatesHandoffConflict() &&
				sealed.PredecessorItemID == task.readyItemID() && sealed.Reentry.HeadSHA == task.HeadSHA)
		}
		return err
	})
	return retired, err
}

func (w *productionPublicationWorkflow) hasRecordedTerminal(
	ctx context.Context, invocationID domain.InvocationID,
) (bool, error) {
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetInbox(ctx, string(invocationID))
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (w *productionPublicationWorkflow) authenticatesTerminal(
	ctx context.Context,
	run domain.Run,
	terminal productionTerminalRecord,
) (bool, error) {
	var (
		entry           store.QueueEntry
		admission       domain.ExecutionAdmission
		executionExport domain.ExecutionExport
	)
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = productionTaskForInvocation(ctx, tx, run.ID, terminal.InvocationID)
		if err != nil {
			return err
		}
		admission, err = tx.GetExecutionAdmissionRecord(ctx, terminal.InvocationID)
		if err != nil {
			return err
		}
		executionExport, err = tx.GetExecutionExportRecord(ctx, terminal.InvocationID)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return false, w.releaseTaskQuarantineIfRowAbsent(ctx, run)
	}
	if err != nil {
		return false, err
	}
	task, err := decodeProductionPublicationTask(entry)
	if err != nil {
		if holdErr := w.holdUnreadableTask(ctx, run, err); holdErr != nil {
			return false, holdErr
		}
		return true, nil
	}
	if err := validateProductionPublicationCompletion(run, task, terminal); err != nil {
		return false, err
	}
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		return authenticateTaskSuccessor(ctx, tx, task)
	}); err != nil {
		return false, err
	}
	stage, stageFound := productionStageForInvocation(run, task.ProducingInvocationID)
	if admission.RunID != task.RunID || !stageFound || admission.StageID != stage.ID ||
		executionExport.AdmissionID != admission.ID ||
		executionExport.InvocationID != task.ProducingInvocationID ||
		executionExport.HeadSHA != task.HeadSHA ||
		task.Replay.ObservedBaseSHA != admission.Base.BaseSHA ||
		task.Replay.ManifestDigest != executionExport.ManifestDigest ||
		!sameOptionalDigest(task.Replay.EvidenceManifestDigest, executionExport.EvidenceManifestDigest) ||
		(task.Replay.CommitPlanDigest != nil) != executionExport.CommitPlanPresent ||
		!productionReplayPrecedesCompletion(task.Replay.ImportOptions.CommitDate, executionExport.RecordedAt) {
		return false, fmt.Errorf("production terminal disagrees with durable publication task: %w",
			domain.ErrParentKeyMismatch)
	}
	return true, releaseProductionQuarantine(
		ctx, w.store, w.attention, productionTaskQuarantinePrefix, run.ID)
}

type ProductionPublicationIdentity struct {
	ProducingInvocationID   domain.InvocationID
	PublicationInvocationID domain.InvocationID
}

func ProductionPublicationCompletion(
	ctx context.Context, tx *store.ReadTx, run domain.Run,
) (ProductionPublicationIdentity, bool, error) {
	entry, err := currentProductionTaskEntry(ctx, tx, run.ID)
	return productionPublicationCompletion(ctx, tx, run, entry, err, false)
}

func productionPublicationCompletion(ctx context.Context, tx *store.ReadTx, run domain.Run, entry store.QueueEntry, entryErr error, allowSuperseded bool) (ProductionPublicationIdentity, bool, error) {
	err := entryErr
	if errors.Is(err, store.ErrNotFound) {
		return ProductionPublicationIdentity{}, false, nil
	}
	if err != nil {
		return ProductionPublicationIdentity{}, false, err
	}
	task, err := decodeProductionPublicationTask(entry)
	if err != nil {
		return ProductionPublicationIdentity{}, false, err
	}
	if task.RunID != run.ID || task.ProjectID != run.ProjectID {
		return ProductionPublicationIdentity{}, false, fmt.Errorf(
			"production publication task disagrees with selected run: %w",
			domain.ErrParentKeyMismatch,
		)
	}
	if !entry.Dispatched() {
		return ProductionPublicationIdentity{}, false, nil
	}
	ready, readyErr := tx.GetAttentionItemRecord(ctx, task.readyItemID())
	if readyErr == nil && ready.Status == domain.StatusSuperseded && !allowSuperseded {
		return ProductionPublicationIdentity{}, false, nil
	} else if readyErr != nil && !errors.Is(readyErr, store.ErrNotFound) {
		return ProductionPublicationIdentity{}, false, readyErr
	}
	if task.reentersInPlace() {
		if errors.Is(readyErr, store.ErrNotFound) {
			return ProductionPublicationIdentity{}, false, nil
		}
		if err := authenticateTaskSuccessor(ctx, tx, task); err != nil {
			return ProductionPublicationIdentity{}, false, err
		}
		binding, err := tx.GetReadyItemPRBinding(ctx, task.readyItemID())
		if err != nil {
			return ProductionPublicationIdentity{}, false, err
		}
		if binding.RunID != task.RunID || binding.PublicationInvocationID != task.PublicationID ||
			binding.HeadSHA != task.HeadSHA {
			return ProductionPublicationIdentity{}, false, fmt.Errorf(
				"re-entered publication binding disagrees with completed task: %w", domain.ErrParentKeyMismatch)
		}
		return ProductionPublicationIdentity{
			ProducingInvocationID:   binding.ProducingInvocationID,
			PublicationInvocationID: task.PublicationID,
		}, true, nil
	}
	if err := authenticateTaskSuccessor(ctx, tx, task); err != nil {
		return ProductionPublicationIdentity{}, false, err
	}
	terminalEntry, err := tx.GetInbox(ctx, string(task.ProducingInvocationID))
	if errors.Is(err, store.ErrNotFound) {
		return ProductionPublicationIdentity{}, false, fmt.Errorf(
			"dispatched production publication task has no terminal record: %w",
			domain.ErrImmutableTransition,
		)
	}
	if err != nil {
		return ProductionPublicationIdentity{}, false, err
	}
	terminal, err := decodeProductionTerminal(terminalEntry, run)
	if err != nil {
		return ProductionPublicationIdentity{}, false, err
	}
	if err := validateProductionPublicationCompletion(run, task, terminal); err != nil {
		return ProductionPublicationIdentity{}, false, err
	}
	return ProductionPublicationIdentity{
		ProducingInvocationID:   task.ProducingInvocationID,
		PublicationInvocationID: task.PublicationID,
	}, true, nil
}

func AuthenticateProductionPublicationReady(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
	identity ProductionPublicationIdentity,
) (bool, error) {
	ready := false
	for _, milestone := range observation.Milestones {
		if milestone.Kind == domain.MilestonePublicationReady &&
			milestone.InvocationID != nil &&
			*milestone.InvocationID == identity.PublicationInvocationID {
			ready = true
			break
		}
	}
	if !ready {
		return false, nil
	}
	itemID := domain.ProductionReadyItemID(run.ID)
	if identity.PublicationInvocationID != domain.ProductionPublicationInvocationID(run.ID) {
		successor, err := tx.GetPublicationSuccessor(ctx, run.ID, identity.PublicationInvocationID)
		if err != nil {
			return false, err
		}
		itemID = successor.ReadyItemID()
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, itemID)
	if err != nil {
		return false, fmt.Errorf("authenticate publication-ready milestone: %w", err)
	}
	if binding.RunID != run.ID ||
		binding.ProducingInvocationID != identity.ProducingInvocationID ||
		binding.PublicationInvocationID != identity.PublicationInvocationID {
		return false, fmt.Errorf(
			"publication-ready binding disagrees with completed publication: %w",
			domain.ErrParentKeyMismatch,
		)
	}
	return true, nil
}

func AuthenticatedProductionRunConclusion(
	ctx context.Context,
	tx *store.ReadTx,
	run domain.Run,
	observation domain.RunObservation,
) (domain.RunConclusion, error) {
	if domain.ConcludeRun(observation).Outcome == domain.RunOutcomeBlocked {
		conclusion, preliminaryErr := signet.AuthenticatedRunConclusion(
			ctx, tx, run, observation, false,
		)
		if preliminaryErr == nil && !conclusion.Final &&
			conclusion.Outcome == domain.RunOutcomePending {
			return conclusion, nil
		}
	}
	identity, completed, err := ProductionPublicationCompletion(ctx, tx, run)
	if domain.ConcludeRun(observation).Outcome == domain.RunOutcomeCompleted {
		itemID, itemErr := tx.PublishedProductionReadyItemID(ctx, run.ID)
		if itemErr != nil {
			return domain.RunConclusion{}, itemErr
		}
		entry, entryErr := productionTaskForReadyItem(ctx, tx, run.ID, itemID)
		identity, completed, err = productionPublicationCompletion(ctx, tx, run, entry, entryErr, true)
	}
	if err != nil {
		return domain.RunConclusion{}, err
	}
	readyAuthenticated := false
	if completed {
		readyAuthenticated, err = AuthenticateProductionPublicationReady(
			ctx, tx, run, observation, identity,
		)
		if err != nil {
			return domain.RunConclusion{}, err
		}
	}
	return signet.AuthenticatedRunConclusion(ctx, tx, run, observation, readyAuthenticated)
}

func validateProductionPublicationCompletion(
	run domain.Run, task productionPublicationTask, terminal productionTerminalRecord,
) error {
	stage, stageFound := productionStageForInvocation(run, task.ProducingInvocationID)
	if run.ID != task.RunID || run.ProjectID != task.ProjectID ||
		!stageFound ||
		terminal.Status != exec.StatusCompleted ||
		terminal.InvocationID != task.ProducingInvocationID || terminal.RunID != task.RunID ||
		terminal.StageID != stage.ID || terminal.HeadSHA != task.HeadSHA ||
		!slices.Equal(terminal.Artifacts, task.Artifacts) || terminal.Summary != task.Summary {
		return fmt.Errorf("production terminal disagrees with durable publication task: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}
