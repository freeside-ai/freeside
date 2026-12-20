package engine

import (
	"errors"
	"fmt"
)

type DurableTransition string

const (
	DurableTransitionSpecificationOutcome  DurableTransition = "specification_outcome"
	DurableTransitionSpecificationAnswer   DurableTransition = "specification_answer"
	DurableTransitionSpecificationApproval DurableTransition = "specification_approval"
	DurableTransitionOperatorFeedback      DurableTransition = "operator_feedback"
	DurableTransitionVerificationEvidence  DurableTransition = "verification_evidence"
	DurableTransitionReviewRequest         DurableTransition = "review_request"
	DurableTransitionReviewResult          DurableTransition = "review_result"
	DurableTransitionFindingAdjudication   DurableTransition = "finding_adjudication"
	DurableTransitionPublicationEffect     DurableTransition = "publication_effect"
	DurableTransitionReadyItem             DurableTransition = "ready_attention_item"
	DurableTransitionTerminalCompletion    DurableTransition = "terminal_completion"
	DurableTransitionUpdateDrainRequest    DurableTransition = "update_drain_request"
	DurableTransitionUpdateDrainCancel     DurableTransition = "update_drain_cancel"
	DurableTransitionUpdateDrainLift       DurableTransition = "update_drain_lift"
	DurableTransitionUpdateDrainForce      DurableTransition = "update_drain_force"
	DurableTransitionDaemonStart           DurableTransition = "daemon_start"
	DurableTransitionDaemonRerun           DurableTransition = "daemon_rerun"
)

var AllDurableTransitions = []DurableTransition{
	DurableTransitionSpecificationOutcome,
	DurableTransitionSpecificationAnswer,
	DurableTransitionSpecificationApproval,
	DurableTransitionOperatorFeedback,
	DurableTransitionVerificationEvidence,
	DurableTransitionReviewRequest,
	DurableTransitionReviewResult,
	DurableTransitionFindingAdjudication,
	DurableTransitionPublicationEffect,
	DurableTransitionReadyItem,
	DurableTransitionTerminalCompletion,
	DurableTransitionUpdateDrainRequest,
	DurableTransitionUpdateDrainCancel,
	DurableTransitionUpdateDrainLift,
	DurableTransitionUpdateDrainForce,
	DurableTransitionDaemonStart,
	DurableTransitionDaemonRerun,
}

func (transition DurableTransition) valid() bool {
	switch transition {
	case DurableTransitionSpecificationOutcome,
		DurableTransitionSpecificationAnswer,
		DurableTransitionSpecificationApproval,
		DurableTransitionOperatorFeedback,
		DurableTransitionVerificationEvidence,
		DurableTransitionReviewRequest,
		DurableTransitionReviewResult,
		DurableTransitionFindingAdjudication,
		DurableTransitionPublicationEffect,
		DurableTransitionReadyItem,
		DurableTransitionTerminalCompletion,
		DurableTransitionUpdateDrainRequest,
		DurableTransitionUpdateDrainCancel,
		DurableTransitionUpdateDrainLift,
		DurableTransitionUpdateDrainForce,
		DurableTransitionDaemonStart,
		DurableTransitionDaemonRerun:
		return true
	default:
		return false
	}
}

type DurableTransitionSide string

const (
	DurableTransitionBefore DurableTransitionSide = "before"
	DurableTransitionAfter  DurableTransitionSide = "after"
)

var AllDurableTransitionSides = []DurableTransitionSide{
	DurableTransitionBefore,
	DurableTransitionAfter,
}

func (side DurableTransitionSide) valid() bool {
	switch side {
	case DurableTransitionBefore, DurableTransitionAfter:
		return true
	default:
		return false
	}
}

type DurableTransitionHook func(DurableTransition, DurableTransitionSide) error

func runDurableTransitionHook(
	hook DurableTransitionHook,
	transition DurableTransition,
	side DurableTransitionSide,
) error {
	if !transition.valid() || !side.valid() {
		return fmt.Errorf("invalid durable transition boundary %q/%q", transition, side)
	}
	if hook == nil {
		return nil
	}
	if err := hook(transition, side); err != nil {
		return fmt.Errorf("%s %s: %w", transition, side,
			errors.Join(err, errProductionCrashSeam))
	}
	return nil
}
