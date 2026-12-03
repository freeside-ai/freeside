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

// This value mirrors signet's private outbox kind. The string is durable
// storage vocabulary, not an exported signet API: the engine is the intended
// production consumer while signet remains the producer.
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
	// purpose is why a specification invocation runs, decided by the chain
	// check that authorized it (#3044). It is nil on every other lane.
	purpose *domain.AttemptPurpose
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

// dispatchPendingInvocations converts signet's committed outbox request into
// durable engine state before starting the external effect. The Run attempt is
// the engine's restart index; after Start succeeds, the outbox row can follow
// its store contract and become dispatched without making the result
// undiscoverable after a daemon restart.
func (e *Engine) dispatchPendingInvocations(ctx context.Context) (int, error) {
	if e.refreshUnattendedHealth != nil {
		if err := e.refreshUnattendedHealth(ctx); err != nil {
			return 0, fmt.Errorf("refresh unattended health before dispatch: %w", err)
		}
	}
	if e.dispatchHeld() {
		return 0, nil
	}
	var (
		pending    pendingIntents
		lost       pendingIntents
		held       bool
		holdReason domain.RunHoldReason
	)
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		// An engine that is not explicitly configured attended_dev honours
		// the whole operating-state gate — the durable operator stop and
		// the blocking system_health rule — before dispatching anything
		// (#319, #321): the intents stay pending, the pass reports no error
		// (a hold is operator-visible state in signet, not a failure, and a
		// Run-loop error would halt attended work too), and a resume or a
		// cleared blocker makes a later pass pick them up. An engine with
		// no admission configuration is included: its dispatches record no
		// operating mode, so whether they are unattended is unknowable, and
		// unknown fails closed against the full gate — the one shared
		// predicate, so this path cannot cover one half and miss the other
		// (a daemon restarted without its configuration runs no
		// in-transaction gate at all for an unrecorded intent). Every
		// durable window routes through this per-pass check; the residual
		// in-process race with a hold committing mid-pass is closed for
		// admitted work by the store's gate inside each admitting
		// transaction, mapped to the same quiet hold below.
		if e.admission == nil || e.admission.environment.OperatingMode == domain.ModeUnattended {
			if err := tx.RequireUnattendedOperationOpen(ctx); err != nil {
				// A held pass still lists the pending production intents so
				// the hold and its typed cause are observable per run
				// (issue #394); the listing is a read, and dispatch below is
				// skipped exactly as before.
				reason, ok := operatingGateHold(err)
				if !ok {
					return err
				}
				held, holdReason = true, reason
			}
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
	// An attempt recorded on a host declared lost is ended here, not run, so
	// no hold and no other intent's refusal keeps it (#2167).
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

// dispatchIntents dispatches each pending intent in turn. onLostHost says
// they are splitLostHostIntents' second part, whose dispatch starts nothing.
func (e *Engine) dispatchIntents(ctx context.Context, pending pendingIntents, onLostHost bool) (int, error) {
	started := 0
	var namingRuns []domain.Run
	defer func() {
		// Dispatch all starts before queuing advisory calls. A later hold or error must
		// not skip naming for tasks whose dispatch already became durable.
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
		if err := releaseProductionQuarantine(
			ctx, e.store, e.signet, specificationMarkerQuarantinePrefix, binding.run.ID,
		); err != nil {
			return started, err
		}
		if waits, err := e.specificationUnconfigured(ctx, binding.run); err != nil {
			return started, err
		} else if waits {
			continue
		}
		// Submission records durable intent before a daemon composition is
		// available to materialize it. Classify a permanent source-input
		// refusal here, before recording an attempt, so a valid submission
		// cannot remain pending forever when the specifier cannot carry it.
		if !attemptRecorded(binding.run, request.InvocationID) {
			if err := e.validateSpecificationInvocationDelivery(ctx, binding.run, binding.invocation); err != nil {
				if errors.Is(err, ErrSpecificationInputUndeliverable) {
					if err := e.recordSpecificationFailure(ctx, binding.run, request, exec.StatusFailed, err.Error()); err != nil {
						return started, err
					}
					continue
				}
				return started, err
			}
		}
		if attemptRecorded(binding.run, request.InvocationID) {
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
			if admission.EgressProfile != domain.EgressProviderOnly {
				cause := fmt.Errorf("%w: specification admission has egress %q",
					errSpecificationMarkerUnreadable, admission.EgressProfile)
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
				); err != nil {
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
			if admission.EgressProfile != domain.EgressProviderOnly {
				return started, fmt.Errorf("discussion admission has egress %q: %w",
					admission.EgressProfile, exec.ErrCapabilityRefused)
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
				); failureErr != nil {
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
		// The production kind is engine-owned, so a malformed row is broken
		// owned state, never another workflow's: it is quarantined behind an
		// operator notice and skipped, never dispatched. Failing the pass
		// instead would hold every later healthy intent in the ordered outbox
		// behind one row that no pass can ever decode (#424). A row this lane
		// could not have filed names no run to quarantine, so it stays loud.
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
		// The production lane is real unattended execution. A missing or
		// attended admission composition keeps the intent durable and pending;
		// starting it would either hand the driver a zero spec or violate
		// attended_dev's prohibition on automatic publication. Hold rather than
		// fail so the daemon's other lanes remain healthy and an unattended
		// composition can pick up the same row untouched.
		if !onLostHost && (e.admission == nil || e.admission.environment.OperatingMode != domain.ModeUnattended) {
			// Every queued production run is held by this composition, not
			// just the entry that surfaced the condition, and the ordered
			// outbox would stop each later pass on this same oldest row: so
			// record the typed hold for this authenticated entry and every
			// remaining attributable one (projection writes only; the
			// remaining rows keep their ordinary authentication for the
			// unattended composition that eventually dispatches them), then
			// return exactly as before.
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
				); failureErr != nil {
					return started, failureErr
				}
				continue
			}
			// A classified hold or refusal is operator-visible run state:
			// record its typed cause before taking the same quiet path as
			// before (issue #394).
			if reason, ok := dispatchHoldReason(err); ok &&
				(invocationDispatchHold(err) || unattendedDispatchRefusal(err)) {
				if obsErr := e.observeRunHold(ctx, request.RunID, request.InvocationID, reason, holdDetailFor(err)); obsErr != nil {
					return started, obsErr
				}
			}
			// Input materialization is scoped to this invocation. Preserve its
			// pending row, but continue so one unavailable blob cannot starve
			// every later healthy submission in the ordered outbox.
			if invocationDispatchHold(err) {
				continue
			}
			// A backend below the floor holds unattended work instead of
			// ending the daemon's reconcile loop. The refusal is already a
			// typed no-op — nothing appended, nothing started — and its own
			// contract is that the intent stays pending for a pass under a
			// conformant backend. Exiting here would mean a daemon started
			// before its conformance record was produced could never pick the
			// work up, which is the opposite of running unattended.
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
				); failureErr != nil {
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

// runBaseLeftBranch reports whether err stops run's attempt instead of
// holding it: image selection found the run's base off its branch
// (ErrRunBaseLeftBranch), and that base is the one the run recorded at its
// first admission, so no later pass can admit the attempt. A run with no
// recorded base selected at the stored tip, which the tip watch may not have
// reread since a force-push; its refusal holds as input_unavailable
// (holdClasses) until the next pass admits it at the new tip. A run admitted
// before #3203 recorded no base either, and holds as it did.
func runBaseLeftBranch(run domain.Run, err error) bool {
	return run.Base != nil && errors.Is(err, ErrRunBaseLeftBranch)
}

// endBaseHold clears the input_unavailable hold an earlier pass may have
// recorded for run while its base could not be read, before its attempt is
// stopped (runBaseLeftBranch). The held-work notice reads the hold, so left
// in place it would keep reporting the stopped run as waiting. It runs
// before the stop is recorded: a pass that fails between the two stops the
// attempt again.
func (e *Engine) endBaseHold(ctx context.Context, runID domain.RunID) error {
	return e.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ClearRunHoldCause(ctx, runID, domain.HoldInputUnavailable)
	})
}

// dispatchIntent runs the lane-independent half of one dispatch: admit if no
// attempt exists, record attempt and admission durably, start the driver, and
// mark the intent dispatched. hold reports the operating-state refusal that
// should quietly end the pass (see the callers' pre-check).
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
	// A launch the budget refuses for good is reported on its run and
	// skipped, so it holds back no other dispatch in this pass.
	if launchMemoryRefusal(err) {
		if noticeErr := noticeLaunchMemoryRefusal(
			ctx, e.store, e.signet, &e.pace, binding.run.ID, invocationID, binding.run.ProjectID, err,
		); noticeErr != nil {
			return started, hold, errors.Join(err, noticeErr)
		}
		return started, hold, nil
	}
	if err == nil && started {
		// Admitted, so a notice an earlier pass raised under a smaller budget
		// no longer describes this run. Not gated on the startup bound: a
		// budget recorded since may have raised the notice.
		return started, hold, releaseProductionQuarantine(ctx, e.store, e.signet, launchMemoryRefusedPrefix, binding.run.ID)
	}
	return started, hold, err
}

// refuseStart answers a start the driver or the engine's start-authority
// check refused: it releases a credentialed attempt's dispatch reservation
// and returns the refusal wrapped as a failed start. One path for both keeps
// a refused check from leaving different state than a refused Start.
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

// refuseNotReadyReplay answers a recorded attempt that waits on its project's
// readiness with a dispatch reservation standing. The reservation counts
// against the usage pool, so one project's hold would keep another project's
// attempt from starting; it is released when the driver has no record of the
// invocation, and the hold stays (#3213). Any other answer from Inspect keeps
// it: the driver may be running the invocation, and releasing a running
// invocation's slot would let the pool run past its limit.
func (e *Engine) refuseNotReadyReplay(
	ctx context.Context, entry store.QueueEntry, invocationID domain.InvocationID, refusal error,
) error {
	if _, err := e.driver.Inspect(ctx, invocationID); !errors.Is(err, exec.ErrUnknownInvocation) {
		return refusal
	}
	return e.refuseStart(ctx, entry, invocationID, true, refusal)
}

// dispatchAdmittedIntent admits, records, and starts one pending intent.
func (e *Engine) dispatchAdmittedIntent(
	ctx context.Context, entry store.QueueEntry, binding invocationBinding,
	stage domain.Stage, invocationID domain.InvocationID,
) (bool, bool, error) {
	if retired, err := e.retireClosedInvocationIntent(ctx, entry, binding.run.ID, binding.invocation.ConversationID, true); err != nil || retired {
		return false, false, err
	}
	// Durable state decides first. The run snapshot already says whether
	// this invocation has an attempt, and a recorded attempt starts under
	// the admission stored beside it, so the live capability gate runs
	// only for an attempt that does not exist yet. Admitting first would
	// let a backend that no longer clears the floor strand work that was
	// already admitted, which is the same mistake as letting the current
	// configuration decide whether to read the record at all.
	var (
		fresh        *store.AdmissionOffers
		admittedBase domain.BaseRevision
		// held is an attempt the driver started whose configuration moved.
		held bool
	)
	if !attemptRecorded(binding.run, invocationID) {
		if err := e.requireQuotaWindowReset(ctx, binding.run, invocationID); err != nil {
			return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		// An update drain holds a new attempt, in every operating mode, and
		// nothing else: a recorded attempt is running work that must start
		// and finish (issue #3104). It comes after the quota park, so a parked
		// attempt keeps the hold that names its window. recordAttempt checks
		// again in the transaction that appends the attempt.
		// A project that is not ready holds its new attempt before admission
		// is derived, so it pays for no base fetch or image selection each
		// pass, and before admission's own policy checks, whose refusals
		// end the pass for every project (#3212). recordAttempt checks
		// again in the same transaction.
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
			// A backend below the floor is a typed refusal (§5.7): nothing
			// is appended and nothing is started, so the intent stays
			// pending for a pass under a backend that clears the floor.
			return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
		}
		if admitted {
			fresh, admittedBase = &offers, base
		}
	} else if lost, err := e.lostHostAdmission(ctx, invocationID); err != nil {
		return false, false, fmt.Errorf("intent %q: %w", entry.IdempotencyKey, err)
	} else if lost != nil {
		// The operator's word ends the attempt: the driver refuses the start
		// and commits its failed outcome, which grants nothing, so nothing
		// that decides whether it may run applies. Admitting it again would
		// move it to another host instead (#2167).
		return e.startRecorded(ctx, entry, binding, invocationID, exec.StartSpecFromAdmission(*lost), func(err error) error {
			return e.refuseStart(ctx, entry, invocationID, false, err)
		})
	} else if reserved, started, err := e.readmitStaleAdmission(ctx, binding, stage, invocationID); err != nil {
		// A recorded attempt that never started and was admitted under a
		// configuration this daemon no longer yields is admitted again here,
		// so the replay below starts under the fresh admission (#3433). A
		// refusal leaves the state the start authority's refusal of the
		// stored admission left: an operating-state refusal holds as
		// recordAttempt's does below, and any other returns the dispatch
		// reservation the stored admission holds, so a held attempt keeps
		// no pool slot.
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
	// recordAttempt reports the admission that is actually durable: on a
	// replay it is the stored one, not a freshly built value whose
	// admission instant (and therefore identity) has moved since. Starting
	// under a fresh id would hand the driver an admission no reader can
	// reconstruct.
	_, effective, bound, err := e.recordAttempt(
		ctx, binding.run.ID, stage.ID, invocationID, binding.purpose, entry.Status, fresh, admittedBase,
	)
	if err != nil {
		// The admitting transaction's operating-state refusal (a stop or a
		// blocking system_health item committed since the pass began) is
		// the pre-check's race-free backstop: hold the remaining intents
		// for a later pass instead of failing the loop. The operator
		// already sees why — the stop notice or the blocking item is open
		// in signet — and the run records the same typed hold the
		// pre-check records, whatever its lane (issue #435).
		if reason, ok := operatingGateHold(err); ok {
			if obsErr := e.observeRunHold(ctx, binding.run.ID, invocationID, reason, holdDetailFor(err)); obsErr != nil {
				return false, false, obsErr
			}
			return false, true, nil
		}
		if fresh == nil && entry.Status == "dispatching" && errors.Is(err, domain.ErrProjectNotReady) {
			return false, false, e.refuseNotReadyReplay(ctx, entry, invocationID, err)
		}
		// A host's recheck can begin between the pass that read its proof as
		// open and this write, or the host can be removed. Either stores no
		// admission to classify by.
		if fresh != nil {
			err = e.holdOffers(ctx, err, fresh.Admissions...)
		}
		return false, false, err
	}
	// A pre-fix daemon may already have recorded a production admission that
	// exceeds the configured driver's deterministic prompt boundary. Inspect
	// first: Start can have succeeded before the outbox dispatch bit committed,
	// and a known invocation's eventual result outranks a replay-time delivery
	// refusal. Only a driver-proven unknown invocation is still safe to refuse.
	// Re-admission's Inspect already proved the driver knows a held one.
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
		// The driver's first start-authority check can wait on GitHub, so it
		// runs outside the pass and this invocation holds until a later pass
		// finds the answer (#3224). A pending check keeps the dispatch
		// reservation; a refused one is refused as a failed Start is. A
		// passed check grants nothing: Start below checks again.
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

// startRecorded hands a recorded attempt to the driver and marks its intent
// dispatched. refuse answers a start the driver refused.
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
		// A capacity, memory, image-upkeep, or quota window hold is current
		// scheduling state, not history; clear those causes when this
		// invocation starts (clearOnStartHoldReasons).
		for _, cause := range clearOnStartHoldReasons {
			if err := tx.ClearRunHoldCause(ctx, binding.run.ID, cause); err != nil {
				return err
			}
		}
		// The started milestone rides the dispatch bookkeeping transaction:
		// it also converges for a replay whose Start already happened
		// (ErrDuplicateStart above), because the fact being recorded is that
		// the invocation was handed to the driver, not that it was handed
		// over just now (issue #394).
		invocation := invocationID
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: binding.run.ID, Kind: domain.MilestoneInvocationStarted,
			InvocationID: &invocation, RecordedAt: time.Now().UTC(),
		})
	}); err != nil {
		// The start already happened, so it counts even though the
		// bookkeeping mark failed; the caller adds startedNow before
		// returning the error.
		return startedNow, false, fmt.Errorf("intent %q: mark dispatched: %w", entry.IdempotencyKey, err)
	}
	// The hold those clears ended no longer paces the next one: the same
	// reason returning inside the refresh interval is a new wait, and
	// skipping it would leave the run showing no hold at all (#727).
	e.pace.forget("hold:" + string(binding.run.ID))
	// The driver holds the invocation now, so a notice that this daemon could
	// not run it (refuseHeldReplay) no longer describes the run.
	if err := releaseProductionQuarantine(
		ctx, e.store, e.signet, admissionConfigurationChangedPrefix, binding.run.ID,
	); err != nil {
		return startedNow, false, err
	}
	return startedNow, false, nil
}

func (e *Engine) acceptCompletedInvocations(ctx context.Context) (int, error) {
	var runs []store.Snapshotted[domain.Run]
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		runs, err = tx.ListRuns(ctx)
		return err
	})
	if err != nil {
		return 0, err
	}

	accepted := 0
	for _, snapshotted := range runs {
		run := snapshotted.Value
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			return tx.RequireRunWorkflowOpen(ctx, run.ID)
		}); errors.Is(err, store.ErrTaskWorkflowClosed) {
			collected, err := e.collectClosedRun(ctx, run)
			accepted += collected
			if err != nil {
				e.logger.Warn("closed workflow execution observation remains unresolved", "run", run.ID, "error", err)
			}
			continue
		} else if err != nil {
			return accepted, err
		}
		owned, err := e.ownsFakeRun(ctx, run)
		if err != nil {
			return accepted, err
		}
		if owned {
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
		// Reading the admission re-runs the mutable reconstruction gate. Signet
		// invokes this closure after dedup and inside the same transaction that
		// commits a genuinely new completion, so the verdict cannot go stale
		// before acceptance.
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

// collectTerminal inspects one attempt and collects its terminal result:
// the lane-independent half of acceptance. ready is false while the
// invocation is still pending or running, or while an unknown invocation's
// intent is still pending dispatch. A gone session without a committed
// result returns an error wrapping ErrInvocationLost; the lanes decide
// whether that is a loop failure (walking skeleton) or a terminal outcome
// to record (production).
func (e *Engine) collectTerminal(ctx context.Context, runID domain.RunID, attempt domain.Attempt) (exec.StageResult, bool, error) {
	return e.collectWorkflowTerminal(ctx, runID, attempt, false)
}

// collectWorkflowTerminal is collectTerminal for an attempt whose workflow
// may be closed. With closed set, an unknown invocation returns an error
// wrapping exec.ErrUnknownInvocation whatever its intent's dispatch state.
func (e *Engine) collectWorkflowTerminal(ctx context.Context, runID domain.RunID, attempt domain.Attempt, closed bool) (exec.StageResult, bool, error) {
	inspection, err := e.driver.Inspect(ctx, attempt.InvocationID)
	if err != nil {
		// An invocation the driver does not know is ambiguous: a pending
		// outbox intent is bookkeeping, not proof of an unstarted driver
		// (Start can succeed and the daemon die before MarkOutboxDispatched).
		// The driver's own answer disambiguates: unknown *and* still pending
		// means the launch never happened — the crash window between the
		// admitting transaction and Start, or a dispatch held by the
		// operator stop (#319) — and the start is the dispatch loop's to
		// replay, so acceptance waits without error. Unknown but already
		// dispatched is a genuinely lost invocation and stays the failure it
		// always was. A known invocation proceeds to collection regardless
		// of the intent's state: a stop halts new starts, never the
		// acceptance of work already running.
		if errors.Is(err, exec.ErrUnknownInvocation) {
			if closed {
				// A closed workflow dispatches nothing more, so the intent's
				// dispatch state can't make unknown a wait: the closed-run
				// collector decides what the absence records.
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
					// A Stop that proved the launch never happened retired the
					// intent (retireStoppedInvocations).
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
	// The inspection is a returned object: validate it before anything
	// trusts its fields, so a driver reporting an impossible pair (a lost
	// session claimed live) fails closed here instead of projecting a lost
	// invocation as observed_live.
	if err := inspection.Validate(); err != nil {
		return exec.StageResult{}, false, fmt.Errorf("inspect: %w", err)
	}
	// Record the paced liveness observation before classifying: what the
	// daemon just saw is observable state whether or not the pass advances
	// (issue #394). Only the mirrored status and live bit cross over.
	if err := e.observeInvocation(ctx, runID, attempt.InvocationID, inspection); err != nil {
		return exec.StageResult{}, false, fmt.Errorf("record observation: %w", err)
	}
	status := inspection.Status
	switch status {
	case exec.StatusPending, exec.StatusRunning:
		return exec.StageResult{}, false, nil
	case exec.StatusCompleted, exec.StatusFailed, exec.StatusCanceled, exec.StatusBlocked, exec.StatusGone:
		// Collect below. A gone session may still carry a committed result.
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

// attemptRecorded reports whether the run snapshot already carries an attempt
// for this invocation. It reads the snapshot the pass already loaded rather
// than the store, and recordAttempt re-checks authoritatively inside its own
// transaction, so a concurrent append between the two is still caught.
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

// attemptIDFor is the deterministic attempt identity for an invocation: the
// engine derives it rather than generating one, so a replayed dispatch and the
// admission recorded beside it name the same attempt.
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
	// A later discuss may already have returned the conversation to awaiting
	// while this older attempt remains in the append-only Run history. Its own
	// immutable agent message is sufficient proof that this result was accepted.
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

// recordAttempt appends the attempt that makes an invocation discoverable
// after a restart and, when the dispatch was admitted, records that admission
// in the same transaction. Splitting the two would leave either an attempt
// with no audited class or an admission for an attempt that was never
// appended, and a crash between them is exactly when the record matters.
// purpose is written only on a new attempt; a replay leaves the recorded
// attempt, purpose included, as it is. fresh is the new attempt's offers,
// one per host it may run on, and the write records the one the store
// places (store.AdmissionOffers); the offers differ only in their host, so
// every check here reads the first. admittedBase is the run's base fresh
// was admitted from (admitAttemptOffers), which the write records on a run
// that has none; it is unused without fresh.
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
					// The attempt is already durable, so this pass must start
					// under whatever admission is stored beside it, never
					// under the one it just built (whose instant, and so
					// whose identity, has moved). The lookup does not depend
					// on this process being configured to admit: an attempt
					// that was admitted stays admitted, and a restart that
					// happens to have lost the configuration must not
					// downgrade it to an unbound start. Reading the record
					// also re-gates it, so a floor raised in the meantime
					// stops the replay here.
					//
					// Readiness is asked of the record as it stands, before
					// that re-gate: a refused re-gate ends the pass for every
					// project, so a project that is not ready would keep the
					// others waiting on a stale policy of its own, and its
					// reservation would stay (#3213). The un-regated record only
					// refuses here; everything below reads the re-gated one.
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
						// Reconstruction was refused, which is not the same as
						// having no record: fail the replay rather than
						// treating a closed gate as a legacy attempt.
						return fmt.Errorf("replayed invocation %q: %w", invocationID, err)
					case found:
						// A recorded admission whose driver never started is
						// still new unattended operation about to begin, so
						// the operating-state gate holds here too (#319): a
						// stop between the record and this dispatch must not
						// leak one last start. The record itself stays
						// readable — this gates the start, not the row.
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
						// A refused or held start gave the reservation back.
						// Taking it again here, in the transaction that checked
						// the pool, keeps a crash after the driver starts, or
						// another lane's admission, from counting this slot as
						// free. A write that changes nothing rolls back below.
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
						// No record exists, so there is no durable decision to
						// honour here and the only question is what to do in
						// its absence. That question, unlike anything about a
						// record that does exist, is legitimately the current
						// configuration's: an engine that admits nothing
						// starts the attempt as it always did, while a
						// configured one falls through and fails closed rather
						// than starting unaudited work.
						bound = false
					default:
						// Configured to admit, but the attempt carries no
						// audited class: fail closed rather than invent one.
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
		// The race-free half of dispatchAdmittedIntent's drain check: a drain
		// requested since that read appends no new attempt.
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
			// The run's first admission records the base every later one
			// starts from (runBase). A run that recorded another base since
			// this admission read it would put this attempt on a commit
			// the run no longer starts at.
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
			// §5.7 requires a waived admission to surface its degraded
			// posture, not only to record the waiver. It lands in this same
			// transaction: an admission committed without its notice would
			// leave unattended work running on the exception with nothing
			// telling the operator so.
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

// requireAdmissionProjectReady holds an unattended admission of a project
// that is not ready, in the admitting transaction (#3212): the readiness
// gate's refusal holds that one invocation (holdClasses), so a project whose
// readiness broke holds only its own launches. An attended admission is not
// gated, as the operating gate never gated one.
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
		// A replay under an unconfigured or attended engine remains governed
		// by its immutable admission record. Such an engine has no live
		// reviewer configuration to compare; the production unattended
		// composition always configures one, which is where this mutable
		// cross-repository gate applies.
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
