package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const kindAgentInvocationRequested = string(domain.AgentInvocationRequestedKind)

type invocationRequest struct {
	InvocationID   domain.InvocationID   `json:"invocation_id"`
	ConversationID domain.ConversationID `json:"conversation_id"`
	ItemID         domain.ItemID         `json:"item_id"`
	ItemVersion    int                   `json:"item_version"`
}

type invocationBinding struct {
	run          domain.Run
	item         domain.AttentionItem
	invocation   domain.AgentInvocation
	conversation domain.Conversation
	purpose      *domain.AttemptPurpose
}

func (e *Engine) reconcileInvocations(ctx context.Context) (int, int, error) {
	started, err := e.dispatchPendingInvocations(ctx)
	if err != nil {
		return started, 0, err
	}
	accepted, err := e.acceptCompletedInvocations(ctx)
	if err != nil {
		return started, accepted, err
	}
	return started, accepted, nil
}

func (e *Engine) dispatchPendingInvocations(ctx context.Context) (int, error) {
	if e.refreshUnattendedHealth != nil {
		if err := e.refreshUnattendedHealth(ctx); err != nil {
			return 0, fmt.Errorf("refresh unattended health before dispatch: %w", err)
		}
	}
	if e.dispatchHeld() {
		return 0, nil
	}
	return e.dispatchOrHoldPending(ctx, false)
}

func (e *Engine) dispatchOrHoldPending(ctx context.Context, recoveryOnly bool) (int, error) {
	var (
		pending    pendingIntents
		lost       pendingIntents
		held       bool
		holdReason domain.RunHoldReason
	)
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		if recoveryOnly {
			held, holdReason = true, domain.HoldBlockingSystemHealth
		} else if e.admission == nil || e.admission.environment.OperatingMode == domain.ModeUnattended {
			if err := tx.RequireUnattendedOperationOpen(ctx); err != nil {
				reason, ok := operatingGateHold(err)
				if !ok {
					return err
				}
				held, holdReason = true, reason
			}
		} else if crashLoop, err := tx.CrashLoopHoldInForce(ctx); err != nil {
			return err
		} else if crashLoop {
			held, holdReason = true, domain.HoldBlockingSystemHealth
		}
		var err error
		pending.agent, err = tx.ListPendingOutbox(ctx, kindAgentInvocationRequested)
		if err != nil {
			return err
		}
		pending.production, err = tx.ListPendingOutbox(ctx, KindProductionInvocationRequested)
		if err != nil {
			return err
		}
		pending.specification, err = tx.ListPendingOutbox(ctx, KindSpecificationInvocationRequested)
		if err != nil {
			return err
		}
		pending.discussion, err = tx.ListPendingOutbox(ctx, KindSpecificationDiscussionRequested)
		if err != nil {
			return err
		}
		pending.remediation, err = tx.ListPendingOutbox(ctx, KindRemediationInvocationRequested)
		if err != nil {
			return err
		}
		pending.feedback, err = tx.ListPendingOutbox(ctx, KindOperatorFeedbackInvocationRequested)
		if err != nil {
			return err
		}
		pending, lost, err = splitLostHostIntents(ctx, tx, pending)
		return err
	})
	if err != nil {
		return 0, err
	}
	ended, err := e.dispatchIntents(ctx, lost, true)
	if err != nil {
		return ended, err
	}
	if held {
		for _, entry := range pending.production {
			invocationID := domain.InvocationID(entry.IdempotencyKey)
			runID, attributable := productionRunIDFromInvocationID(invocationID)
			if !attributable {
				continue
			}
			if err := e.observeRunHold(ctx, runID, invocationID, holdReason, holdDetail{}); err != nil {
				return ended, err
			}
		}
		for _, entry := range pending.specification {
			request, binding, err := e.loadSpecificationBinding(ctx, entry)
			if err != nil {
				quarantined, quarantineErr := e.quarantinePendingSpecificationMarker(ctx, entry, err)
				if quarantineErr != nil {
					return ended, quarantineErr
				}
				if quarantined {
					continue
				}
				return ended, err
			}
			if err := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, holdReason, holdDetail{}); err != nil {
				return ended, err
			}
		}
		for _, entry := range pending.discussion {
			request, binding, err := e.loadSpecificationDiscussionBinding(ctx, entry)
			if err != nil {
				quarantined, quarantineErr := e.quarantinePendingSpecificationDiscussionMarker(ctx, entry, err)
				if quarantineErr != nil {
					return ended, quarantineErr
				}
				if quarantined {
					continue
				}
				return ended, err
			}
			if err := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, holdReason, holdDetail{}); err != nil {
				return ended, err
			}
		}
		for _, entry := range pending.remediation {
			request, err := decodeRemediationRequest(entry)
			if err != nil {
				quarantined, quarantineErr := e.quarantinePendingRemediationMarker(ctx, entry, err)
				if quarantineErr != nil {
					return ended, quarantineErr
				}
				if quarantined {
					continue
				}
				return ended, err
			}
			binding, err := e.loadRemediationBinding(ctx, request)
			if err != nil {
				quarantined, quarantineErr := e.quarantinePendingRemediationMarker(ctx, entry, err)
				if quarantineErr != nil {
					return ended, quarantineErr
				}
				if quarantined {
					continue
				}
				return ended, err
			}
			if err := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, holdReason, holdDetail{}); err != nil {
				return ended, err
			}
		}
		for _, entry := range pending.feedback {
			request, binding, err := e.loadOperatorFeedbackBinding(ctx, entry)
			if err != nil {
				quarantined, quarantineErr := e.quarantinePendingOperatorFeedbackMarker(ctx, entry, err)
				if quarantineErr != nil {
					return ended, quarantineErr
				}
				if quarantined {
					continue
				}
				return ended, err
			}
			if err := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, holdReason, holdDetail{}); err != nil {
				return ended, err
			}
		}
		return ended, nil
	}
	started, err := e.dispatchIntents(ctx, pending, false)
	return ended + started, err
}

func (e *Engine) dispatchIntents(ctx context.Context, pending pendingIntents, onLostHost bool) (int, error) {
	started := 0
	var namingRuns []domain.Run
	defer func() {
		for _, run := range namingRuns {
			e.enqueueTaskName(run)
		}
	}()
	for _, entry := range pending.agent {
		request, binding, err := e.loadInvocationRequest(ctx, entry)
		if err != nil {
			if errors.Is(err, errForeignWorkflow) {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		stage, ok := findFeedbackStage(binding.run)
		if !ok {
			return started, fmt.Errorf("intent %q: run %q has no feedback stage",
				entry.IdempotencyKey, binding.run.ID)
		}
		startedNow, hold, err := e.dispatchIntent(ctx, entry, binding, stage, request.InvocationID)
		started += boolCount(startedNow)
		if err != nil {
			if reason, ok := dispatchHoldReason(err); ok {
				if obsErr := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			if invocationDispatchHold(err) {
				continue
			}
			if unattendedDispatchRefusal(err) {
				return started, nil
			}
			return started, err
		}
		if hold {
			return started, nil
		}
	}
	for _, entry := range pending.specification {
		request, binding, err := e.loadSpecificationBinding(ctx, entry)
		if err != nil {
			quarantined, quarantineErr := e.quarantinePendingSpecificationMarker(ctx, entry, err)
			if quarantineErr != nil {
				return started, quarantineErr
			}
			if quarantined {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		replayed := attemptRecorded(binding.run, request.InvocationID)
		if !replayed {
			if err := releaseProductionQuarantine(
				ctx, e.store, e.signet, specificationMarkerQuarantinePrefix, binding.run.ID,
			); err != nil {
				return started, err
			}
		}
		if waits, err := e.specificationUnconfigured(ctx, binding.run); err != nil {
			return started, err
		} else if waits {
			continue
		}
		if !replayed && !onLostHost {
			if waits, err := e.holdForPrerequisites(ctx, entry, binding.run, request); err != nil {
				return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
			} else if waits {
				continue
			}
		}
		if !replayed {
			if err := e.validateSpecificationInvocationDelivery(ctx, binding.run, binding.invocation); err != nil {
				if errors.Is(err, ErrSpecificationInputUndeliverable) {
					if err := e.recordSpecificationFailure(
						ctx, binding.run, request, exec.StatusFailed, err.Error(),
					); err != nil && !errors.Is(err, store.ErrTaskWorkflowClosed) {
						return started, err
					}
					continue
				}
				return started, err
			}
		}
		if replayed {
			var admission domain.ExecutionAdmission
			if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				admission, err = tx.GetExecutionAdmissionRecord(ctx, request.InvocationID)
				return err
			}); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					cause := fmt.Errorf("%w: specification admission is missing", errSpecificationMarkerUnreadable)
					quarantined, quarantineErr := e.quarantinePendingSpecificationMarker(ctx, entry, cause)
					if quarantineErr != nil {
						return started, quarantineErr
					}
					if quarantined {
						continue
					}
				}
				return started, fmt.Errorf("intent %q admission: %w", entry.IdempotencyKey, err)
			}
			if !specificationEgressFitsClass(admission) {
				cause := fmt.Errorf("%w: specification admission has egress %q on backend %q",
					errSpecificationMarkerUnreadable, admission.EgressProfile, admission.Backend)
				quarantined, quarantineErr := e.quarantinePendingSpecificationMarker(ctx, entry, cause)
				if quarantineErr != nil {
					return started, quarantineErr
				}
				if quarantined {
					continue
				}
				return started, cause
			}
		} else if e.admission == nil || e.admission.environment.EgressProfile != domain.EgressProviderOnly {
			return started, fmt.Errorf("specification requires provider_only admission: %w", exec.ErrCapabilityRefused)
		}
		stage, ok := findSpecificationStage(binding.run)
		if !ok {
			cause := fmt.Errorf("%w: specification stage missing", errSpecificationMarkerUnreadable)
			quarantined, quarantineErr := e.quarantinePendingSpecificationMarker(ctx, entry, cause)
			if quarantineErr != nil {
				return started, quarantineErr
			}
			if quarantined {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, cause)
		}
		if replayed {
			if err := releaseProductionQuarantine(
				ctx, e.store, e.signet, specificationMarkerQuarantinePrefix, binding.run.ID,
			); err != nil {
				return started, err
			}
		} else if !onLostHost {
			nextEntry, handled, err := e.prefetchBoundIssue(ctx, binding.run, request)
			if err != nil {
				return started, err
			}
			if handled {
				if nextEntry == nil {
					continue
				}
				entry = *nextEntry
				request, binding, err = e.loadSpecificationBinding(ctx, entry)
				if err != nil {
					return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
				}
			}
		}
		startedNow, hold, err := e.dispatchIntent(ctx, entry, binding, stage, request.InvocationID)
		started += boolCount(startedNow)
		if err == nil && !hold {
			namingRuns = append(namingRuns, binding.run)
		}
		if err != nil {
			if runBaseLeftBranch(binding.run, err) {
				if err := e.endBaseHold(ctx, binding.run.ID); err != nil {
					return started, err
				}
				if err := e.recordSpecificationFailureWithCause(
					ctx, binding.run, request, exec.StatusFailed, err.Error(),
					domain.FailureCauseBaseLeftBranch, "",
				); err != nil && !errors.Is(err, store.ErrTaskWorkflowClosed) {
					return started, err
				}
				continue
			}
			if reason, ok := dispatchHoldReason(err); ok {
				if obsErr := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			if invocationDispatchHold(err) {
				continue
			}
			if unattendedDispatchRefusal(err) {
				return started, nil
			}
			return started, err
		}
		if hold {
			return started, nil
		}
	}
	for _, entry := range pending.discussion {
		request, binding, err := e.loadSpecificationDiscussionBinding(ctx, entry)
		if err != nil {
			quarantined, quarantineErr := e.quarantinePendingSpecificationDiscussionMarker(ctx, entry, err)
			if quarantineErr != nil {
				return started, quarantineErr
			}
			if quarantined {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if err := releaseProductionQuarantine(
			ctx, e.store, e.signet, specificationDiscussionMarkerQuarantinePrefix, binding.run.ID,
		); err != nil {
			return started, err
		}
		if waits, err := e.specificationUnconfigured(ctx, binding.run); err != nil {
			return started, err
		} else if waits {
			continue
		}
		if attemptRecorded(binding.run, request.InvocationID) {
			var admission domain.ExecutionAdmission
			if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				admission, err = tx.GetExecutionAdmissionRecord(ctx, request.InvocationID)
				return err
			}); err != nil {
				return started, fmt.Errorf("intent %q admission: %w", entry.IdempotencyKey, err)
			}
			if !specificationEgressFitsClass(admission) {
				return started, fmt.Errorf("discussion admission has egress %q on backend %q: %w",
					admission.EgressProfile, admission.Backend, exec.ErrCapabilityRefused)
			}
		} else {
			deliveryErr := e.validateProspectiveDelivery(
				ctx, binding.run, binding.invocation, e.specification.promptPackage, true, nil,
			)
			if errors.Is(deliveryErr, ErrSpecificationInputUndeliverable) {
				if err := e.acceptSpecDiscussionReply(ctx, request, unavailableSpecDiscussionReply); err != nil {
					return started, err
				}
				continue
			}
			if deliveryErr != nil {
				return started, deliveryErr
			}
			if e.admission == nil || e.admission.environment.EgressProfile != domain.EgressProviderOnly {
				return started, fmt.Errorf("specification discussion requires provider_only admission: %w", exec.ErrCapabilityRefused)
			}
		}
		stage, ok := findSpecificationStage(binding.run)
		if !ok {
			return started, fmt.Errorf("intent %q: specification stage missing", entry.IdempotencyKey)
		}
		startedNow, hold, err := e.dispatchIntent(ctx, entry, binding, stage, request.InvocationID)
		started += boolCount(startedNow)
		if err != nil {
			if runBaseLeftBranch(binding.run, err) {
				if err := e.endBaseHold(ctx, binding.run.ID); err != nil {
					return started, err
				}
				if err := e.acceptSpecDiscussionReply(ctx, request, unavailableSpecDiscussionReply); err != nil {
					return started, err
				}
				continue
			}
			if reason, ok := dispatchHoldReason(err); ok {
				if obsErr := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			if invocationDispatchHold(err) {
				continue
			}
			if unattendedDispatchRefusal(err) {
				return started, nil
			}
			return started, err
		}
		if hold {
			return started, nil
		}
	}
	for _, entry := range pending.remediation {
		request, err := decodeRemediationRequest(entry)
		if err != nil {
			quarantined, quarantineErr := e.quarantinePendingRemediationMarker(ctx, entry, err)
			if quarantineErr != nil {
				return started, quarantineErr
			}
			if quarantined {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		binding, err := e.loadRemediationBinding(ctx, request)
		if err != nil {
			quarantined, quarantineErr := e.quarantinePendingRemediationMarker(ctx, entry, err)
			if quarantineErr != nil {
				return started, quarantineErr
			}
			if quarantined {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if err := releaseProductionQuarantine(
			ctx, e.store, e.signet, remediationMarkerQuarantinePrefix, binding.run.ID,
		); err != nil {
			return started, err
		}
		stage, ok := findRemediationStage(binding.run, request.Round)
		if !ok {
			return started, fmt.Errorf("intent %q: run %q has no remediation stage",
				entry.IdempotencyKey, binding.run.ID)
		}
		startedNow, hold, err := e.dispatchIntent(ctx, entry, binding, stage, request.InvocationID)
		started += boolCount(startedNow)
		if err != nil {
			baseLeft := runBaseLeftBranch(binding.run, err)
			if baseLeft {
				if holdErr := e.endBaseHold(ctx, binding.run.ID); holdErr != nil {
					return started, holdErr
				}
			}
			if errors.Is(err, ErrRemediationInputUndeliverable) || baseLeft {
				cause := domain.FailureCauseUnknown
				if baseLeft {
					cause = domain.FailureCauseBaseLeftBranch
				}
				if failureErr := e.recordProductionDeliveryRefusal(
					ctx, binding.run, stage, request.InvocationID, err.Error(), cause,
				); failureErr != nil && !errors.Is(failureErr, store.ErrTaskWorkflowClosed) {
					return started, failureErr
				}
				continue
			}
			if reason, ok := dispatchHoldReason(err); ok {
				if obsErr := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			if invocationDispatchHold(err) {
				continue
			}
			if unattendedDispatchRefusal(err) {
				return started, nil
			}
			return started, err
		}
		if hold {
			return started, nil
		}
	}
	for _, entry := range pending.production {
		markerRunID, attributable := productionRunIDFromInvocationID(
			domain.InvocationID(entry.IdempotencyKey))
		request, err := authenticateProductionMarker(entry, markerRunID)
		if err != nil {
			if attributable {
				quarantined, quarantineErr := e.quarantinePendingProductionMarker(
					ctx, markerRunID, err)
				if quarantineErr != nil {
					return started, quarantineErr
				}
				if quarantined {
					continue
				}
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if !onLostHost && (e.admission == nil || e.admission.environment.OperatingMode != domain.ModeUnattended) {
			if err := e.observeRunHold(ctx, request.RunID, request.InvocationID,
				domain.HoldAttendedModeActive, holdDetail{}); err != nil {
				return started, err
			}
			for _, held := range pending.production {
				if held.IdempotencyKey == entry.IdempotencyKey {
					continue
				}
				invocationID := domain.InvocationID(held.IdempotencyKey)
				runID, attributable := productionRunIDFromInvocationID(invocationID)
				if !attributable {
					continue
				}
				if err := e.observeRunHold(ctx, runID, invocationID,
					domain.HoldAttendedModeActive, holdDetail{}); err != nil {
					return started, err
				}
			}
			return started, nil
		}
		binding, err := e.loadProductionBinding(ctx, request)
		if err != nil {
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		stage, ok := findProductionStage(binding.run)
		if !ok {
			return started, fmt.Errorf("intent %q: run %q has no %s stage",
				entry.IdempotencyKey, binding.run.ID, productionStageName)
		}
		startedNow, hold, err := e.dispatchIntent(ctx, entry, binding, stage, request.InvocationID)
		started += boolCount(startedNow)
		if err == nil && !hold {
			namingRuns = append(namingRuns, binding.run)
		}
		if err != nil {
			baseLeft := runBaseLeftBranch(binding.run, err)
			if baseLeft {
				if holdErr := e.endBaseHold(ctx, binding.run.ID); holdErr != nil {
					return started, holdErr
				}
			}
			if errors.Is(err, ErrProductionInputUndeliverable) || baseLeft {
				cause := domain.FailureCauseUnknown
				if baseLeft {
					cause = domain.FailureCauseBaseLeftBranch
				}
				if failureErr := e.recordProductionDeliveryRefusal(
					ctx, binding.run, stage, request.InvocationID, err.Error(), cause,
				); failureErr != nil && !errors.Is(failureErr, store.ErrTaskWorkflowClosed) {
					return started, failureErr
				}
				continue
			}
			if reason, ok := dispatchHoldReason(err); ok &&
				(invocationDispatchHold(err) || unattendedDispatchRefusal(err)) {
				if obsErr := e.observeRunHold(ctx, request.RunID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			if invocationDispatchHold(err) {
				continue
			}
			if unattendedDispatchRefusal(err) {
				return started, nil
			}
			return started, err
		}
		if hold {
			return started, nil
		}
	}
	for _, entry := range pending.feedback {
		request, binding, err := e.loadOperatorFeedbackBinding(ctx, entry)
		if err != nil {
			quarantined, quarantineErr := e.quarantinePendingOperatorFeedbackMarker(ctx, entry, err)
			if quarantineErr != nil {
				return started, quarantineErr
			}
			if quarantined {
				continue
			}
			return started, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if err := releaseProductionQuarantine(
			ctx, e.store, e.signet, operatorFeedbackMarkerQuarantinePrefix, binding.run.ID,
		); err != nil {
			return started, err
		}
		stage, ok := findOperatorFeedbackStage(binding.run, request.InvocationID)
		if !ok {
			return started, fmt.Errorf("intent %q: run %q has no operator-feedback stage",
				entry.IdempotencyKey, binding.run.ID)
		}
		startedNow, hold, err := e.dispatchIntent(ctx, entry, binding, stage, request.InvocationID)
		started += boolCount(startedNow)
		if err != nil {
			baseLeft := runBaseLeftBranch(binding.run, err)
			if baseLeft {
				if holdErr := e.endBaseHold(ctx, binding.run.ID); holdErr != nil {
					return started, holdErr
				}
			}
			if errors.Is(err, ErrProductionInputUndeliverable) || baseLeft {
				cause := domain.FailureCauseUnknown
				if baseLeft {
					cause = domain.FailureCauseBaseLeftBranch
				}
				if failureErr := e.recordProductionDeliveryRefusal(
					ctx, binding.run, stage, request.InvocationID, err.Error(), cause,
				); failureErr != nil && !errors.Is(failureErr, store.ErrTaskWorkflowClosed) {
					return started, failureErr
				}
				continue
			}
			if reason, ok := dispatchHoldReason(err); ok {
				if obsErr := e.observeRunHold(ctx, binding.run.ID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			if invocationDispatchHold(err) {
				continue
			}
			if unattendedDispatchRefusal(err) {
				return started, nil
			}
			return started, err
		}
		if hold {
			return started, nil
		}
	}
	return started, nil
}

func runBaseLeftBranch(run domain.Run, err error) bool {
	return run.Base != nil && errors.Is(err, ErrRunBaseLeftBranch)
}

func (e *Engine) endBaseHold(ctx context.Context, runID domain.RunID) error {
	return e.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ClearRunHoldCause(ctx, runID, domain.HoldInputUnavailable)
	})
}

func (e *Engine) dispatchIntent(
	ctx context.Context, entry store.QueueEntry, binding invocationBinding,
	stage domain.Stage, invocationID domain.InvocationID,
) (bool, bool, error) {
	started, hold, err := e.dispatchAdmittedIntent(ctx, entry, binding, stage, invocationID)
	err = e.hostRefusal(ctx, invocationID, err)
	if orderErr := recordLaunchOrder(
		ctx, e.store, e.signet, binding.run.ID, invocationID, err, time.Now().UTC(),
	); orderErr != nil {
		return started, hold, errors.Join(err, orderErr)
	}
	if launchMemoryRefusal(err) {
		if noticeErr := noticeLaunchMemoryRefusal(
			ctx, e.store, e.signet, &e.pace, binding.run.ID, invocationID, binding.run.ProjectID, err,
		); noticeErr != nil {
			return started, hold, errors.Join(err, noticeErr)
		}
		return started, hold, nil
	}
	if err == nil && started {
		return started, hold, releaseProductionQuarantine(ctx, e.store, e.signet, launchMemoryRefusedPrefix, binding.run.ID)
	}
	return started, hold, err
}

func (e *Engine) refuseStart(
	ctx context.Context, entry store.QueueEntry, invocationID domain.InvocationID, reserved bool, err error,
) error {
	if reserved {
		if releaseErr := e.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.ReleaseOutboxDispatch(ctx, string(invocationID))
		}); releaseErr != nil {
			return fmt.Errorf("intent %q release dispatch reservation: %w",
				entry.IdempotencyKey, errors.Join(err, releaseErr))
		}
	}
	return fmt.Errorf("intent %q: start: %w", entry.IdempotencyKey, err)
}

func (e *Engine) refuseNotReadyReplay(
	ctx context.Context, entry store.QueueEntry, invocationID domain.InvocationID, refusal error,
) error {
	if _, err := e.driver.Inspect(ctx, invocationID); !errors.Is(err, exec.ErrUnknownInvocation) {
		return refusal
	}
	return e.refuseStart(ctx, entry, invocationID, true, refusal)
}

func (e *Engine) dispatchAdmittedIntent(
	ctx context.Context, entry store.QueueEntry, binding invocationBinding,
	stage domain.Stage, invocationID domain.InvocationID,
) (bool, bool, error) {
	if retired, err := e.retireClosedInvocationIntent(ctx, entry, binding.run.ID, binding.invocation.ConversationID, true); err != nil || retired {
		return false, false, err
	}
	var (
		fresh        *store.AdmissionOffers
		admittedBase domain.BaseRevision
		held         bool
	)
	if !attemptRecorded(binding.run, invocationID) {
		if err := e.requireQuotaWindowReset(ctx, binding.run, invocationID); err != nil {
			return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			if err := tx.RequireNewWorkOpen(ctx); err != nil {
				return err
			}
			if e.admission == nil || e.admission.environment.OperatingMode == domain.ModeUnattended {
				return requireProjectReady(ctx, e.readinessGate, tx, binding.run.ProjectID)
			}
			return nil
		}); err != nil {
			return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		offers, base, admitted, err := e.admitAttemptOffers(ctx, binding, stage, invocationID)
		if err != nil {
			return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if admitted {
			fresh, admittedBase = &offers, base
		}
	} else if reserved, err := e.refuseRecordedWardLaunch(ctx, invocationID); err != nil {
		return false, false, e.refuseStart(ctx, entry, invocationID, reserved, err)
	} else if lost, err := e.lostHostAdmission(ctx, invocationID); err != nil {
		return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
	} else if lost != nil {
		return e.startRecorded(ctx, entry, binding, invocationID, exec.StartSpecFromAdmission(*lost), func(err error) error {
			return e.refuseStart(ctx, entry, invocationID, false, err)
		})
	} else if reserved, started, err := e.readmitStaleAdmission(ctx, binding, stage, invocationID); err != nil {
		if reason, ok := operatingGateHold(err); ok {
			if obsErr := e.observeRunHold(ctx, binding.run.ID, invocationID, reason, holdDetailFor(err)); obsErr != nil {
				return false, false, obsErr
			}
			return false, true, nil
		}
		return false, false, e.refuseStart(ctx, entry, invocationID, reserved, err)
	} else {
		held = started
	}
	_, effective, bound, err := e.recordAttempt(
		ctx, binding.run.ID, stage.ID, invocationID, binding.purpose, entry.Status, fresh, admittedBase,
	)
	if err != nil {
		if reason, ok := operatingGateHold(err); ok {
			if obsErr := e.observeRunHold(ctx, binding.run.ID, invocationID, reason, holdDetailFor(err)); obsErr != nil {
				return false, false, obsErr
			}
			return false, true, nil
		}
		if fresh == nil && entry.Status == "dispatching" && errors.Is(err, domain.ErrProjectNotReady) {
			return false, false, e.refuseNotReadyReplay(ctx, entry, invocationID, err)
		}
		if fresh != nil {
			err = e.holdOffers(ctx, err, fresh.Admissions...)
		}
		return false, false, err
	}
	if bound && fresh == nil && !held {
		if err := e.validateProductionReplayDelivery(ctx, invocationID, effective); err != nil {
			return false, false, fmt.Errorf(
				"intent %q production delivery: %w", entry.IdempotencyKey, err)
		}
	}
	startSpec := exec.StartSpec{RunID: binding.run.ID, StageID: stage.ID}
	if bound {
		startSpec = exec.StartSpecFromAdmission(effective)
	}
	refuse := func(err error) error {
		return e.refuseStart(ctx, entry, invocationID, bound && effective.AuthIdentityID != nil, err)
	}
	if held {
		refuse = func(err error) error {
			return e.refuseHeldReplay(ctx, entry, binding, invocationID, err)
		}
	}
	if e.startAuthority != nil {
		checked, err := e.startChecks.take(ctx, startCheckKey{invocationID, startSpec.AdmissionID}, func(ctx context.Context) error {
			return e.startAuthority(ctx, invocationID, startSpec)
		})
		if !checked {
			return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, errStartAuthorityPending)
		}
		if err != nil {
			return false, false, refuse(err)
		}
	}
	return e.startRecorded(ctx, entry, binding, invocationID, startSpec, refuse)
}

func (e *Engine) startRecorded(
	ctx context.Context, entry store.QueueEntry, binding invocationBinding,
	invocationID domain.InvocationID, startSpec exec.StartSpec, refuse func(error) error,
) (bool, bool, error) {
	startedNow := false
	if err := e.launchTaskInvocation(ctx, binding.run, func(launchCtx context.Context) error {
		return e.driver.Start(launchCtx, invocationID, startSpec)
	}); err != nil {
		if !errors.Is(err, exec.ErrDuplicateStart) {
			return false, false, refuse(err)
		}
	} else {
		startedNow = true
		if invocationID == productionInvocationID(binding.run.ID) {
			e.startedRoots.Store(invocationID, struct{}{})
		}
	}
	if err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.MarkOutboxDispatched(ctx, entry.IdempotencyKey); err != nil {
			return err
		}
		for _, cause := range clearOnStartHoldReasons {
			if err := tx.ClearRunHoldCause(ctx, binding.run.ID, cause); err != nil {
				return err
			}
		}
		invocation := invocationID
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: binding.run.ID, Kind: domain.MilestoneInvocationStarted,
			InvocationID: &invocation, RecordedAt: time.Now().UTC(),
		})
	}); err != nil {
		return startedNow, false, fmt.Errorf("intent %q: mark dispatched: %w", entry.IdempotencyKey, err)
	}
	e.pace.forget("hold:" + string(binding.run.ID))
	if err := releaseProductionQuarantine(
		ctx, e.store, e.signet, admissionConfigurationChangedPrefix, binding.run.ID,
	); err != nil {
		return startedNow, false, err
	}
	return startedNow, false, nil
}

func (e *Engine) acceptCompletedInvocations(ctx context.Context) (int, error) {
	runs, err := e.workflowRuns(ctx)
	if err != nil {
		return 0, err
	}
	accepted := 0
	for _, entry := range runs {
		run := entry.run
		if err := entry.requireOpen(ctx, e.store); errors.Is(err, store.ErrTaskWorkflowClosed) {
			collected, err := e.collectClosedRun(ctx, run)
			accepted += collected
			if err != nil {
				e.logger.Warn("closed workflow execution observation remains unresolved", "run", run.ID, "error", err)
			}
			continue
		} else if err != nil {
			return accepted, err
		}
		approval, err := entry.fakeRunApproval(ctx, e.signet)
		if err != nil {
			return accepted, err
		}
		if approval != nil {
			stage, ok := findFeedbackStage(run)
			if !ok {
				continue
			}
			for _, attempt := range stage.Attempts {
				didAccept, err := e.acceptAttempt(ctx, run, attempt)
				if errors.Is(err, store.ErrTaskWorkflowClosed) {
					continue
				}
				if err != nil {
					return accepted, fmt.Errorf("run %q invocation %q: %w", run.ID, attempt.InvocationID, err)
				}
				accepted += boolCount(didAccept)
			}
			continue
		}
		ownedProduction, err := e.ownsProductionRun(ctx, run)
		if err != nil {
			return accepted, err
		}
		if !ownedProduction {
			ownedSpecification, err := e.ownsSpecificationRun(ctx, run)
			if err != nil {
				return accepted, err
			}
			if !ownedSpecification {
				continue
			}
			stage, ok := findSpecificationStage(run)
			if !ok {
				continue
			}
			for _, attempt := range stage.Attempts {
				didAccept, err := e.acceptSpecificationAttempt(ctx, run, attempt)
				if errors.Is(err, store.ErrTaskWorkflowClosed) {
					continue
				}
				if err != nil {
					return accepted, fmt.Errorf("run %q invocation %q: %w", run.ID, attempt.InvocationID, err)
				}
				accepted += boolCount(didAccept)
			}
			continue
		}
		for _, stage := range run.Stages {
			if len(stage.Attempts) == 0 {
				continue
			}
			expected, ok := productionStageForInvocation(run, stage.Attempts[0].InvocationID)
			if !ok || expected.ID != stage.ID {
				continue
			}
			for _, attempt := range stage.Attempts {
				didAccept, err := e.acceptProductionAttempt(ctx, run, attempt)
				if errors.Is(err, store.ErrTaskWorkflowClosed) {
					continue
				}
				if err != nil {
					return accepted, fmt.Errorf("run %q invocation %q: %w", run.ID, attempt.InvocationID, err)
				}
				accepted += boolCount(didAccept)
			}
		}
	}
	return accepted, nil
}

func (e *Engine) acceptAttempt(ctx context.Context, run domain.Run, attempt domain.Attempt) (bool, error) {
	if attempt.ID != attemptIDFor(attempt.InvocationID) {
		return false, fmt.Errorf("attempt %q disagrees with invocation %q: %w",
			attempt.ID, attempt.InvocationID, domain.ErrParentKeyMismatch)
	}
	binding, err := e.loadInvocationBinding(ctx, attempt.InvocationID)
	if err != nil {
		return false, err
	}
	if binding.run.ID != run.ID || attempt.StageID != feedbackStageID(run.ID) {
		return false, fmt.Errorf("attempt binding disagrees with run: %w", domain.ErrParentKeyMismatch)
	}
	accepted, err := completionAlreadyAccepted(binding.conversation, attempt.InvocationID)
	if err != nil {
		return false, err
	}
	if accepted {
		return false, nil
	}

	result, ready, err := e.collectTerminal(ctx, run.ID, attempt)
	if err != nil {
		return false, err
	}
	if !ready {
		return false, nil
	}
	if result.Status != exec.StatusCompleted {
		return false, fmt.Errorf("result status %q: %w", result.Status, ErrInvocationUnsuccessful)
	}

	if err := e.signet.AcceptAgentCompletion(ctx, attempt.InvocationID, signet.AgentReply{
		Body: result.Summary, Attachments: result.Artifacts,
	}, signet.WithPreCommitGate(func(ctx context.Context, tx *store.ReadTx) error {
		_, _, err := tx.LookupExecutionAdmission(ctx, attempt.InvocationID)
		if err != nil {
			return fmt.Errorf("invocation %q is no longer admissible: %w", attempt.InvocationID, err)
		}
		return nil
	})); err != nil {
		return false, fmt.Errorf("accept result: %w", err)
	}
	return true, nil
}

func (e *Engine) collectTerminal(ctx context.Context, runID domain.RunID, attempt domain.Attempt) (exec.StageResult, bool, error) {
	return e.collectWorkflowTerminal(ctx, runID, attempt, false)
}

func (e *Engine) collectWorkflowTerminal(ctx context.Context, runID domain.RunID, attempt domain.Attempt, closed bool) (exec.StageResult, bool, error) {
	inspection, err := e.driver.Inspect(ctx, attempt.InvocationID)
	if err != nil {
		if errors.Is(err, exec.ErrUnknownInvocation) {
			if closed {
				return exec.StageResult{}, false, fmt.Errorf("inspect: %w", err)
			}
			var pendingDispatch, stopped bool
			if outboxErr := e.store.Read(ctx, func(tx *store.ReadTx) error {
				entry, getErr := tx.GetOutbox(ctx, string(attempt.InvocationID))
				if getErr != nil {
					return getErr
				}
				pendingDispatch = !entry.Dispatched()
				if !pendingDispatch {
					stopped, getErr = endedUnderStop(ctx, tx, runID, attempt.InvocationID)
				}
				return getErr
			}); outboxErr != nil {
				return exec.StageResult{}, false, fmt.Errorf("outbox intent: %w", outboxErr)
			}
			if pendingDispatch || stopped {
				return exec.StageResult{}, false, nil
			}
		}
		return exec.StageResult{}, false, fmt.Errorf("inspect: %w", err)
	}
	if err := inspection.Validate(); err != nil {
		return exec.StageResult{}, false, fmt.Errorf("inspect: %w", err)
	}
	if err := e.observeInvocation(ctx, runID, attempt.InvocationID, inspection); err != nil {
		return exec.StageResult{}, false, fmt.Errorf("record observation: %w", err)
	}
	status := inspection.Status
	switch status {
	case exec.StatusPending, exec.StatusRunning:
		e.attemptsInFlight.Store(true)
		return exec.StageResult{}, false, nil
	case exec.StatusCompleted, exec.StatusFailed, exec.StatusCanceled, exec.StatusBlocked, exec.StatusGone:
	default:
		return exec.StageResult{}, false, fmt.Errorf("inspect returned status %q: %w", status, exec.ErrInvalidStatus)
	}

	result, err := e.driver.Collect(ctx, attempt.InvocationID)
	if err != nil {
		if status == exec.StatusGone && errors.Is(err, exec.ErrNoResult) {
			return exec.StageResult{}, false, fmt.Errorf("%w: %w", ErrInvocationLost, err)
		}
		return exec.StageResult{}, false, fmt.Errorf("collect: %w", err)
	}
	if err := result.Validate(); err != nil {
		return exec.StageResult{}, false, fmt.Errorf("validate collected result: %w", err)
	}
	if result.InvocationID != attempt.InvocationID {
		return exec.StageResult{}, false, fmt.Errorf("collected invocation_id %q, want %q: %w",
			result.InvocationID, attempt.InvocationID, domain.ErrParentKeyMismatch)
	}
	if status != exec.StatusGone && result.Status != status {
		return exec.StageResult{}, false, fmt.Errorf("collected status %q disagrees with inspected %q: %w",
			result.Status, status, exec.ErrInvalidStatus)
	}
	if err := appendUsageObservations(ctx, e.store, attempt.InvocationID, result.Usage); err != nil {
		return exec.StageResult{}, false, err
	}
	e.reportClaudeUsage(ctx, attempt.InvocationID, result.ClaudeUsage)
	return result, true, nil
}

func (e *Engine) loadInvocationRequest(ctx context.Context, entry store.QueueEntry) (invocationRequest, invocationBinding, error) {
	request, err := decodeInvocationRequest(entry.Payload)
	if err != nil {
		return invocationRequest{}, invocationBinding{}, err
	}
	if string(request.InvocationID) != entry.IdempotencyKey {
		return invocationRequest{}, invocationBinding{}, fmt.Errorf(
			"payload invocation_id %q disagrees with key %q: %w",
			request.InvocationID, entry.IdempotencyKey, domain.ErrParentKeyMismatch,
		)
	}
	binding, err := e.loadInvocationBinding(ctx, request.InvocationID)
	if err != nil {
		return invocationRequest{}, invocationBinding{}, err
	}
	if *binding.invocation.ConversationID != request.ConversationID ||
		binding.item.ID != request.ItemID || binding.item.ItemVersion != request.ItemVersion {
		return invocationRequest{}, invocationBinding{}, fmt.Errorf(
			"durable invocation binding disagrees with payload: %w", domain.ErrParentKeyMismatch,
		)
	}
	return request, binding, nil
}

func attemptRecorded(run domain.Run, invocationID domain.InvocationID) bool {
	for _, stage := range run.Stages {
		for _, attempt := range stage.Attempts {
			if attempt.InvocationID == invocationID {
				return true
			}
		}
	}
	return false
}

func attemptIDFor(invocationID domain.InvocationID) domain.AttemptID {
	return domain.AttemptID("attempt-" + string(invocationID))
}

func (e *Engine) loadInvocationBinding(ctx context.Context, invocationID domain.InvocationID) (invocationBinding, error) {
	var binding invocationBinding
	var names *domain.DisplayNames
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		binding.invocation, err = tx.GetAgentInvocation(ctx, invocationID)
		if err != nil {
			return err
		}
		if binding.invocation.ConversationID == nil {
			return fmt.Errorf("invocation has no conversation binding: %w", domain.ErrEmptyID)
		}
		binding.conversation, err = tx.GetConversation(ctx, *binding.invocation.ConversationID)
		if err != nil {
			return err
		}
		if binding.invocation.ThroughSequence > len(binding.conversation.Messages) ||
			binding.conversation.Messages[binding.invocation.ThroughSequence-1].Author != domain.AuthorUser {
			return fmt.Errorf("invocation conversation prefix is not present: %w", domain.ErrParentKeyMismatch)
		}

		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		matches := 0
		for _, snapshotted := range items {
			item := snapshotted.Value
			if item.ConversationID == nil || *item.ConversationID != *binding.invocation.ConversationID {
				continue
			}
			matches++
			binding.item = item
		}
		if matches != 1 {
			return fmt.Errorf("conversation %q binds %d attention items, want 1",
				*binding.invocation.ConversationID, matches)
		}
		if binding.item.Subject.RunID == nil || *binding.item.Subject.RunID == "" {
			return fmt.Errorf("attention item %q has no run binding: %w", binding.item.ID, domain.ErrEmptyID)
		}
		binding.run, err = tx.GetRun(ctx, *binding.item.Subject.RunID)
		if err != nil {
			return err
		}
		names, err = tx.DisplayNamesFor(ctx, binding.run.ProjectID, runSubject(binding.run))
		if err != nil {
			return err
		}
		marker, err := tx.GetAttentionItem(ctx, initialItemID(binding.run.ID))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: run %q has no fake workflow marker", errForeignWorkflow, binding.run.ID)
			}
			return fmt.Errorf("fake workflow marker for run %q: %w", binding.run.ID, err)
		}
		if !sameWorkflowItem(marker, initialItem(binding.run, names)) {
			return fmt.Errorf("fake workflow marker for run %q disagrees with its binding: %w",
				binding.run.ID, domain.ErrParentKeyMismatch)
		}
		if marker.Status != domain.StatusResolved {
			return fmt.Errorf("fake workflow marker for run %q has status %q, want resolved: %w",
				binding.run.ID, marker.Status, domain.ErrParentKeyMismatch)
		}
		return nil
	})
	if err != nil {
		return invocationBinding{}, err
	}
	if !sameWorkflowItem(binding.item, feedbackItem(binding.run, names)) {
		return invocationBinding{}, fmt.Errorf("attention item %q is not the feedback item for run %q: %w",
			binding.item.ID, binding.run.ID, domain.ErrParentKeyMismatch)
	}
	return binding, nil
}

func completionAlreadyAccepted(conversation domain.Conversation, invocationID domain.InvocationID) (bool, error) {
	wantMessage := domain.MessageID("msg-agent-" + string(invocationID))
	found := false
	for _, message := range conversation.Messages {
		if message.ID == wantMessage {
			if message.Author != domain.AuthorAgent {
				return false, fmt.Errorf("accepted message %q has author %q, want agent",
					wantMessage, message.Author)
			}
			found = true
			break
		}
	}
	if found {
		return true, nil
	}
	switch conversation.Status {
	case domain.ConversationAwaitingAgent:
		return false, nil
	case domain.ConversationIdle:
		return false, fmt.Errorf("conversation is idle without accepted message %q", wantMessage)
	}
	return false, fmt.Errorf("conversation status %q is invalid", conversation.Status)
}

func decodeInvocationRequest(payload []byte) (invocationRequest, error) {
	var request invocationRequest
	if err := strictjson.Decode(payload, &request, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return invocationRequest{}, errors.New("decode payload: trailing JSON value")
		}
		return invocationRequest{}, fmt.Errorf("decode payload: %w", err)
	}
	if request.InvocationID == "" || request.ConversationID == "" || request.ItemID == "" {
		return invocationRequest{}, fmt.Errorf("decode payload: required identity is empty: %w", domain.ErrEmptyID)
	}
	if request.ItemVersion < 1 {
		return invocationRequest{}, fmt.Errorf("decode payload: item_version %d: %w", request.ItemVersion, domain.ErrNonPositive)
	}
	return request, nil
}

func (e *Engine) recordAttempt(
	ctx context.Context, runID domain.RunID, stageID domain.StageID,
	invocationID domain.InvocationID, purpose *domain.AttemptPurpose,
	outboxStatus string, fresh *store.AdmissionOffers, admittedBase domain.BaseRevision,
) (bool, domain.ExecutionAdmission, bool, error) {
	added := false
	var effective domain.ExecutionAdmission
	bound := fresh != nil
	err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, runID); err != nil {
			return err
		}
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		stageIndex := -1
		for i, stage := range run.Stages {
			for _, attempt := range stage.Attempts {
				if attempt.InvocationID == invocationID {
					if stage.ID != stageID ||
						attempt.ID != attemptIDFor(invocationID) {
						return fmt.Errorf("invocation %q is already bound to attempt %q in stage %q: %w",
							invocationID, attempt.ID, stage.ID, domain.ErrParentKeyMismatch)
					}
					record, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
					if err != nil && !errors.Is(err, store.ErrNotFound) {
						return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
					}
					if err == nil {
						if record.AuthIdentityID != nil && outboxStatus == "dispatching" && (e.databaseLock == nil || !e.databaseLock.Held()) {
							return ErrDispatchRecoveryUnlocked
						}
						if err := e.requireAdmissionProjectReady(ctx, &tx.ReadTx, record, run.ProjectID); err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
					}
					stored, found, err := tx.LookupExecutionAdmission(ctx, invocationID)
					switch {
					case err != nil:
						return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
					case found:
						if err := tx.RequireUnattendedAdmissible(ctx, stored); err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
						if err := e.requireReviewConfigurationApproved(ctx, tx, stored); err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
						if err := tx.RequireUsagePoolCapacity(ctx, stored); err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
						if err := tx.RequireReplayPlace(ctx, stored); err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
						memory, err := e.executionMemory(ctx, &tx.ReadTx, run, stored)
						if err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
						if err := tx.RequireExecutionMemory(ctx, stored, memory); err != nil {
							return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
						}
						effective, bound = stored, true
						if stored.AuthIdentityID != nil {
							reserved, err := tx.TryMarkOutboxDispatching(ctx, string(invocationID))
							if err != nil {
								return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
							}
							if reserved {
								added = true
								return nil
							}
						}
					case e.admission == nil:
						bound = false
					default:
						return fmt.Errorf("replayed invocation %q has no admission: %w",
							invocationID, store.ErrNotFound)
					}
					return errReplay
				}
			}
			if stage.ID == stageID {
				stageIndex = i
			}
		}
		if stageIndex < 0 {
			return fmt.Errorf("run %q has no stage %q", runID, stageID)
		}
		if err := tx.RequireNewWorkOpen(ctx); err != nil {
			return err
		}
		if fresh != nil {
			if err := e.requireAdmissionProjectReady(ctx, &tx.ReadTx, fresh.Admissions[0], run.ProjectID); err != nil {
				return err
			}
			if err := e.requireReviewConfigurationApproved(ctx, tx, fresh.Admissions[0]); err != nil {
				return err
			}
			switch {
			case run.Base == nil:
				run.Base = &admittedBase
			case *run.Base != admittedBase:
				return fmt.Errorf("run base %s, admission resolved %s: %w", run.Base.BaseSHA, admittedBase.BaseSHA,
					errors.Join(errRunBaseRecorded, exec.ErrInputUnavailable))
			}
		}
		stage := run.Stages[stageIndex]
		stage.Attempts = append(stage.Attempts, domain.Attempt{
			ID:           attemptIDFor(invocationID),
			StageID:      stage.ID,
			Number:       len(stage.Attempts) + 1,
			InvocationID: invocationID,
			Purpose:      purpose,
		})
		run.Stages[stageIndex] = stage
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if fresh != nil {
			memory, err := e.executionMemory(ctx, &tx.ReadTx, run, fresh.Admissions[0])
			if err != nil {
				return err
			}
			if effective, err = tx.RecordExecutionAdmissionReserving(ctx, *fresh, memory); err != nil {
				return err
			}
			if effective.BackupEncryptionWaiver != nil {
				createdAt := e.admission.now().UTC()
				subject := domain.Subject{
					Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID,
				}
				names, err := tx.DisplayNamesFor(ctx, run.ProjectID, subject)
				if err != nil {
					return err
				}
				item, err := waivedPostureItem(
					run, invocationID, *effective.BackupEncryptionWaiver, createdAt, names,
				)
				if err != nil {
					return err
				}
				if err := tx.PutAttentionItem(ctx, item); err != nil {
					return err
				}
			}
		}
		added = true
		return nil
	})
	if errors.Is(err, errReplay) {
		return true, effective, bound, nil
	}
	if err != nil {
		return false, domain.ExecutionAdmission{}, false,
			fmt.Errorf("record invocation %q on run %q: %w", invocationID, runID, err)
	}
	return added, effective, bound, nil
}

func (e *Engine) requireAdmissionProjectReady(
	ctx context.Context, tx *store.ReadTx, admission domain.ExecutionAdmission, project domain.ProjectID,
) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	return requireProjectReady(ctx, e.readinessGate, tx, project)
}

func (e *Engine) requireReviewConfigurationApproved(
	ctx context.Context, tx *store.WriteTx, admission domain.ExecutionAdmission,
) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	if e.admission == nil ||
		e.admission.environment.OperatingMode != domain.ModeUnattended {
		return nil
	}
	return tx.RequireReviewConfigurationApproved(
		ctx, e.admission.environment.ReviewConfigurationDigest,
	)
}

func findFeedbackStage(run domain.Run) (domain.Stage, bool) {
	for _, stage := range run.Stages {
		if stage.ID == feedbackStageID(run.ID) && stage.Name == feedbackStageName {
			return stage, true
		}
	}
	return domain.Stage{}, false
}
