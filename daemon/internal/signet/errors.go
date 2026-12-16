package signet

import (
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrActionNotAllowedForType = errors.New("action is not allowed for attention type")

var ErrCallerSetDecidedAt = errors.New("decided_at is stamped by the accepting transaction, never caller-set")

var ErrUnsupportedAction = errors.New("action's transaction is not yet available at this boundary")

var ErrDoctorUnavailable = errors.New("doctor is unavailable")

var (
	ErrInvalidProposalDecisionPayload            = errors.New("proposal decision payload is invalid")
	ErrInvalidFindingAdjudicationDecisionPayload = errors.New("finding adjudication decision payload is invalid")
	ErrAlternativeNotOffered                     = errors.New("finding adjudication alternative was not offered")
	ErrInvalidCapabilityRetryDecisionPayload     = errors.New("capability retry decision payload is invalid")
	ErrCapabilityManifestNotOffered              = errors.New("capability manifest was not offered")
	ErrInvalidAlternateAgentDecisionPayload      = errors.New("alternate agent decision payload is invalid")
	ErrAlternateAgentNotOffered                  = errors.New("alternate agent was not offered")
	ErrProposalAdmissionRequired                 = errors.New("task proposal requires atomic proposal admission")
	ErrProposalSnoozed                           = errors.New("proposal is snoozed")
)

var ErrAlternateAgentNotQualified = errors.New("the agent is not an alternate the failure qualifies now")

var ErrAlternateAgentSelectionUnserved = errors.New("the alternate's model or effort is not one its enrollment serves")

var ErrTaskNotParked = errors.New("the task has no attempt parked on an exhausted quota window")

var ErrTaskStopped = errors.New("the task was stopped, so this decision can't take effect")

var ErrRerunNeedsRevisedTrustProfile = errors.New(
	"this candidate already passed verification under the current trust profile; " +
		"activate a revised trust profile before rerunning")

var ErrCapabilityNotRegistered = errors.New("device has not registered a capability contract")

var ErrActionSurfaceMismatch = errors.New("referenced decision action surface is not valid for this command")

var ErrComprehensionEventUnbacked = errors.New("comprehension event references no matching accepted command")

var ErrMessageRequired = errors.New("discuss requires a non-empty message")

var ErrAnswerRouteRequired = errors.New("answer_and_retry on an implementation-stage question requires an answer_route")

var ErrContentNotAllowed = errors.New("action does not carry conversation content")

var ErrAttachmentNotStored = errors.New("referenced attachment is not in the artifact store")

var ErrAttachmentsUnavailable = errors.New("attachment store is not configured")

var ErrInvalidSubmitTaskPayload = errors.New("submit_task payload is invalid")

var ErrTaskSubmissionUnavailable = errors.New("task submission is not available")

var ErrAgentReplyPending = errors.New("conversation has an unconsumed agent turn")

type AgentPendingError struct {
	CommandID string
	Item      domain.AttentionItem
	Snapshot  store.Snapshot
}

func (e *AgentPendingError) Error() string {
	return fmt.Sprintf("command %q rejected: conversation for item %q has an unconsumed agent turn",
		e.CommandID, e.Item.ID)
}

func (e *AgentPendingError) Is(target error) bool { return target == ErrAgentReplyPending }

var ErrStaleVersion = errors.New("command was prepared against superseded state")

type StaleVersionError struct {
	CommandID   string
	Replacement domain.AttentionItem
	Snapshot    store.Snapshot
}

func (e *StaleVersionError) Error() string {
	return fmt.Sprintf("command %q is stale: item %q is at version %d",
		e.CommandID, e.Replacement.ID, e.Replacement.ItemVersion)
}

func (e *StaleVersionError) Is(target error) bool { return target == ErrStaleVersion }

var ErrClosedItem = errors.New("item is no longer open for decisions")

type ClosedItemError struct {
	CommandID string
	Item      domain.AttentionItem
	Snapshot  store.Snapshot
}

func (e *ClosedItemError) Error() string {
	return fmt.Sprintf("command %q rejected: item %q is %s at version %d",
		e.CommandID, e.Item.ID, e.Item.Status, e.Item.ItemVersion)
}

func (e *ClosedItemError) Is(target error) bool { return target == ErrClosedItem }

func translateRejection(err error, snap store.Snapshot) error {
	var stale *store.StaleCommandError
	if errors.As(err, &stale) {
		return &StaleVersionError{CommandID: stale.CommandID, Replacement: stale.Replacement, Snapshot: snap}
	}
	var closed *store.ClosedItemError
	if errors.As(err, &closed) {
		return &ClosedItemError{CommandID: closed.CommandID, Item: closed.Item, Snapshot: snap}
	}
	return err
}
