package signet

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var allowedActionsByType = map[domain.AttentionType]map[domain.Action]struct{}{
	domain.AttentionSpecApproval: actionSet(
		domain.ActionApprove, domain.ActionRequestChanges, domain.ActionDiscuss, domain.ActionStop,
	),
	domain.AttentionReviewDiminishing: actionSet(
		domain.ActionFinishNow, domain.ActionApplyThenFinish,
		domain.ActionContinueUnderPolicy, domain.ActionConvertToPolicy,
	),
	domain.AttentionReviewDispute: actionSet(
		domain.ActionApprove, domain.ActionDiscuss, domain.ActionStop, domain.ActionAdjudicateFindings,
	),
	domain.AttentionReviewContradiction: actionSet(domain.ActionRecoverReview),
	domain.AttentionReviewConfiguration: actionSet(
		domain.ActionAdoptReviewConfiguration, domain.ActionDiscuss, domain.ActionStop,
	),
	domain.AttentionFindingAdjudication: actionSet(
		domain.ActionAcceptRecommendedRoute, domain.ActionChooseAlternativeRoute,
		domain.ActionDiscuss, domain.ActionStop,
	),
	domain.AttentionExecutionFailure: actionSet(
		domain.ActionRetry, domain.ActionRetryWithCapability, domain.ActionRetryWithAlternateAgent,
		domain.ActionDiscuss, domain.ActionStop,
	),
	domain.AttentionAgentQuestion: actionSet(
		domain.ActionAnswerAndRetry, domain.ActionAnswerWithoutRetry, domain.ActionStop,
	),
	domain.AttentionPublishBlocked: actionSet(
		domain.ActionRerunTrustEvaluation,
		domain.ActionInspectTrustFailure, domain.ActionOpenPR, domain.ActionStop,
	),
	domain.AttentionReadyForFinalReview: actionSet(
		domain.ActionOpenPR, domain.ActionReturnToAgent, domain.ActionMarkSeen,
		domain.ActionDismiss, domain.ActionStop,
	),
	domain.AttentionTaskProposal: actionSet(
		domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze,
	),
	domain.AttentionEffectProposal: actionSet(
		domain.ActionApprove, domain.ActionApproveWithChanges, domain.ActionDecline, domain.ActionSnooze,
	),
	domain.AttentionSystemHealth: actionSet(
		domain.ActionAcknowledge, domain.ActionRunDoctor, domain.ActionStopUnattended,
		domain.ActionResumeUnattended, domain.ActionResolveReenrollment,
		domain.ActionDeclareHostLost,
	),
	domain.AttentionBlocked: actionSet(),
}

func actionSet(actions ...domain.Action) map[domain.Action]struct{} {
	set := make(map[domain.Action]struct{}, len(actions))
	for _, action := range actions {
		set[action] = struct{}{}
	}
	return set
}

func validateRequestedActions(item domain.AttentionItem) error {
	allowed, known := allowedActionsByType[item.Type]
	if !known {
		return fmt.Errorf("attention type %q: %w", item.Type, domain.ErrUnknownAttentionType)
	}
	if len(item.RequestedDecision) == 0 {
		if item.Type == domain.AttentionBlocked {
			return nil
		}
		return fmt.Errorf("attention type %q: %w", item.Type, domain.ErrNoActions)
	}
	for _, action := range item.RequestedDecision {
		if _, ok := allowed[action]; !ok {
			return fmt.Errorf("action %q is not allowed for attention type %q: %w",
				action, item.Type, ErrActionNotAllowedForType)
		}
		if action == domain.ActionOpenPR && item.PRReference == nil {
			return fmt.Errorf("action %q needs a pr reference on attention type %q: %w",
				action, item.Type, ErrActionNotAllowedForType)
		}
	}
	return nil
}
