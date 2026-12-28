package signet

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type ClientCommand struct {
	CommandID             string
	DeviceID              domain.DeviceID
	Kind                  domain.CommandKind
	ExpectedEntityVersion int64
	Payload               DecisionPayload
	StopTask              StopTaskPayload
	CompleteTask          CompleteTaskPayload
	DeleteTask            DeleteTaskPayload
	SubmitTask            SubmitTaskPayload
	RefreshUsage          RefreshUsagePayload
	ReassignCollector     ReassignCollectorPayload
	SetPoolLimit          SetPoolLimitPayload
	ChangeTaskLine        ChangeTaskLinePayload
	SetRoutingPolicy      SetRoutingPolicyPayload
	MoveParkedTask        MoveParkedTaskPayload
	ControlAutomation     domain.AutomationControlRequest
	SetWorkflowPolicy     SetWorkflowPolicyPayload
	SendWriterMessage     SendWriterMessagePayload
}

type SubmitTaskPayload struct {
	ProjectID   domain.ProjectID
	Source      string
	Name        string
	TaskLines   []domain.TaskLineChoice `json:",omitempty"`
	Attachments []TaskAttachmentInput   `json:",omitempty"`

	RefuseUnfinishedDuplicate bool  `json:",omitempty"`
	DependsOnIssues           []int `json:",omitempty"`
}

type TaskAttachmentInput struct {
	Digest    domain.Digest             `json:"digest"`
	Name      domain.TaskAttachmentName `json:"name"`
	MediaType string                    `json:"media_type"`
}

type DecisionPayload struct {
	ItemID                      domain.ItemID
	Action                      domain.Action
	ItemVersion                 int
	PRHeadSHA                   string
	ArtifactDigests             []domain.Digest
	Message                     string
	Attachments                 []domain.Digest
	TaskProposalRevision        *TaskProposalRevisionInput
	EffectProposalRevision      *EffectProposalRevisionInput
	SnoozeUntil                 *time.Time
	AlternativeChoices          []AlternativeChoice
	FindingRoutes               []FindingRouteChoice `json:",omitempty"`
	CapabilityManifestDigest    *domain.Digest
	AlternateAgentChoice        *AlternateAgentChoice
	TaskLines                   []domain.TaskLineChoice
	AnswerRoute                 *domain.AnswerRoute
	QuestionAnswers             []domain.QuestionAnswer
	DecisionActionSurfaceDigest *domain.Digest
}

type AlternativeChoice struct {
	FindingID domain.FindingID         `json:"finding_id"`
	Route     domain.AdjudicationRoute `json:"route"`
}

type FindingRouteChoice struct {
	FindingID domain.FindingID         `json:"finding_id"`
	Route     domain.AdjudicationRoute `json:"route"`
	Reason    string                   `json:"reason,omitempty"`
}

type TaskProposalRevisionInput struct {
	Intent            domain.TaskProposalIntent `json:"intent"`
	ExpectedCostUnits int                       `json:"expected_cost_units"`
	Scope             domain.TaskProposalScope  `json:"scope"`
}

func (in TaskProposalRevisionInput) validate() error {
	return (domain.TaskProposalParameters{
		SubjectHandle: "server-bound", Intent: in.Intent,
		ExpectedCostUnits: in.ExpectedCostUnits, Scope: in.Scope,
	}).Validate()
}

type EffectProposalRevisionInput struct {
	Resolves bool `json:"resolves"`
}

func decisionMessage(payload DecisionPayload) (string, error) {
	if payload.Action != domain.ActionAdjudicateFindings && payload.FindingRoutes != nil {
		return "", ErrInvalidReviewDisputeDecisionPayload
	}
	if payload.Action != domain.ActionRetryWithAlternateAgent && payload.AlternateAgentChoice != nil {
		return "", ErrInvalidAlternateAgentDecisionPayload
	}
	answers := payload.Action == domain.ActionAnswerAndRetry || payload.Action == domain.ActionAnswerWithoutRetry
	if payload.QuestionAnswers != nil && !answers {
		return "", fmt.Errorf("action %q question_answers: %w", payload.Action, ErrContentNotAllowed)
	}
	switch payload.Action {
	case domain.ActionAdjudicateFindings:
		if len(payload.FindingRoutes) == 0 || payload.AlternativeChoices != nil ||
			payload.TaskProposalRevision != nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil || payload.Message != "" || len(payload.Attachments) != 0 ||
			payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidReviewDisputeDecisionPayload
		}
		message, err := canonicalFindingRoutes(payload.FindingRoutes)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidReviewDisputeDecisionPayload, err)
		}
		return message, nil
	case domain.ActionStartWithChanges:
		if payload.TaskProposalRevision == nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil || payload.Message != "" ||
			payload.AlternativeChoices != nil || payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidProposalDecisionPayload
		}
		if err := payload.TaskProposalRevision.validate(); err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidProposalDecisionPayload, err)
		}
		body, err := json.Marshal(payload.TaskProposalRevision)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidProposalDecisionPayload, err)
		}
		return string(body), nil
	case domain.ActionApproveWithChanges:
		if payload.EffectProposalRevision == nil || payload.TaskProposalRevision != nil ||
			payload.SnoozeUntil != nil || payload.Message != "" ||
			payload.AlternativeChoices != nil || payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidProposalDecisionPayload
		}
		body, err := json.Marshal(payload.EffectProposalRevision)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidProposalDecisionPayload, err)
		}
		return string(body), nil
	case domain.ActionSnooze:
		if payload.SnoozeUntil == nil || payload.TaskProposalRevision != nil ||
			payload.EffectProposalRevision != nil || payload.Message != "" ||
			payload.SnoozeUntil.Location() != time.UTC || payload.AlternativeChoices != nil ||
			payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidProposalDecisionPayload
		}
		return payload.SnoozeUntil.Format(time.RFC3339Nano), nil
	case domain.ActionChooseAlternativeRoute:
		if payload.TaskProposalRevision != nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil ||
			payload.Message != "" || len(payload.AlternativeChoices) == 0 ||
			payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidFindingAdjudicationDecisionPayload
		}
		return canonicalAlternativeChoices(payload.AlternativeChoices)
	case domain.ActionAcceptRecommendedRoute:
		if payload.TaskProposalRevision != nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil ||
			payload.Message != "" || payload.AlternativeChoices != nil ||
			payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidFindingAdjudicationDecisionPayload
		}
		return "", nil
	case domain.ActionRetryWithCapability:
		if payload.TaskProposalRevision != nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil ||
			payload.Message != "" || payload.AlternativeChoices != nil ||
			payload.CapabilityManifestDigest == nil ||
			!contentaddr.Valid(string(*payload.CapabilityManifestDigest)) {
			return "", ErrInvalidCapabilityRetryDecisionPayload
		}
		return string(*payload.CapabilityManifestDigest), nil
	case domain.ActionRetryWithAlternateAgent:
		if payload.TaskProposalRevision != nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil || payload.Message != "" || len(payload.Attachments) != 0 ||
			payload.AlternativeChoices != nil || payload.CapabilityManifestDigest != nil ||
			payload.AlternateAgentChoice == nil {
			return "", ErrInvalidAlternateAgentDecisionPayload
		}
		choice, err := payload.AlternateAgentChoice.choice()
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrInvalidAlternateAgentDecisionPayload, err)
		}
		return choice.Message(), nil
	default:
		if payload.TaskProposalRevision != nil || payload.EffectProposalRevision != nil ||
			payload.SnoozeUntil != nil ||
			payload.AlternativeChoices != nil || payload.CapabilityManifestDigest != nil {
			return "", ErrInvalidProposalDecisionPayload
		}
		if payload.QuestionAnswers != nil {
			message, err := domain.RenderQuestionAnswers(payload.QuestionAnswers, payload.Message)
			if err != nil {
				return "", fmt.Errorf("action %q question_answers: %w", payload.Action, err)
			}
			return message, nil
		}
		return payload.Message, nil
	}
}

type CommandResult struct {
	Record          domain.Command
	Stop            *domain.StopTaskReceipt
	Complete        *domain.CompleteTaskReceipt
	Delete          *domain.DeleteTaskReceipt
	Submission      *domain.TaskSubmission
	Receipt         *domain.CommandReceipt
	OperatorMessage *domain.OperatorMessage
	Revision        int64
}

type kindedCommandRecord struct {
	Kind domain.CommandKind `json:"kind"`
	domain.Command
}

type kindedSubmissionRecord struct {
	Kind domain.CommandKind `json:"kind"`
	domain.TaskSubmission
	TaskLines []TaskLineChoice `json:"task_lines,omitempty"`
}

func (r CommandResult) MarshalJSON() ([]byte, error) {
	wire := struct {
		Record   any   `json:"record"`
		Revision int64 `json:"revision"`
	}{Revision: r.Revision}
	if r.Stop != nil {
		wire.Record = struct {
			Kind domain.CommandKind `json:"kind"`
			domain.StopTaskReceipt
		}{domain.CommandKindStopTask, *r.Stop}
	} else if r.Complete != nil {
		wire.Record = struct {
			Kind domain.CommandKind `json:"kind"`
			domain.CompleteTaskReceipt
		}{domain.CommandKindCompleteTask, *r.Complete}
	} else if r.Delete != nil {
		wire.Record = struct {
			Kind domain.CommandKind `json:"kind"`
			domain.DeleteTaskReceipt
		}{domain.CommandKindDeleteTask, *r.Delete}
	} else if r.Receipt != nil {
		record, err := kindedReceiptRecord(*r.Receipt)
		if err != nil {
			return nil, err
		}
		wire.Record = record
	} else if r.OperatorMessage != nil {
		wire.Record = struct {
			Kind domain.CommandKind `json:"kind"`
			domain.OperatorMessage
		}{domain.CommandKindSendWriterMessage, *r.OperatorMessage}
	} else if r.Submission != nil {
		wire.Record = kindedSubmissionRecord{
			Kind: domain.CommandKindSubmitTask, TaskSubmission: *r.Submission,
			TaskLines: wireTaskLineChoices(r.Submission.TaskLines),
		}
	} else {
		wire.Record = kindedCommandRecord{Kind: domain.CommandKindDecision, Command: r.Record}
	}
	return json.Marshal(wire)
}

func kindedReceiptRecord(receipt domain.CommandReceipt) (any, error) {
	kind := receipt.Kind()
	switch kind {
	case domain.CommandKindRefreshUsage:
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.UsageRefreshReceipt
		}{kind, receipt.UsageRefresh}, nil
	case domain.CommandKindReassignCollector:
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.CollectorReassignmentReceipt
		}{kind, receipt.CollectorReassignment}, nil
	case domain.CommandKindSetPoolLimit:
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.PoolLimitChangeReceipt
		}{kind, receipt.PoolLimitChange}, nil
	case domain.CommandKindChangeTaskLine:
		var line *TaskLine
		if receipt.TaskLineChange.Line != nil {
			projected := wireTaskLine(*receipt.TaskLineChange.Line)
			line = &projected
		}
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.TaskLineChangeReceipt
			Selection *domain.TaskLineSelection `json:"selection"`
			Line      *TaskLine                 `json:"line"`
		}{kind, receipt.TaskLineChange, receipt.TaskLineChange.Selection, line}, nil
	case domain.CommandKindSetRoutingPolicy:
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.RoutingPolicyChangeReceipt
			Policy RoutingPolicyWire `json:"policy"`
		}{kind, receipt.RoutingPolicyChange, renderRoutingPolicy(receipt.RoutingPolicyChange.Policy)}, nil
	case domain.CommandKindControlAutomation:
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.AutomationControlReceipt
		}{kind, receipt.AutomationControl}, nil
	case domain.CommandKindSetWorkflowPolicy:
		return struct {
			Kind domain.CommandKind `json:"kind"`
			*domain.WorkflowPolicyChangeReceipt
		}{kind, receipt.WorkflowPolicyChange}, nil
	case domain.CommandKindMoveParkedTask:
		move := receipt.ParkedTaskMove
		if move.Choice == nil || move.Retry.Selection == nil {
			return nil, domain.ErrCommandReceiptArms
		}
		return struct {
			Kind domain.CommandKind `json:"kind"`
			domain.CommandIdentity
			TaskID domain.TaskID              `json:"task_id"`
			Choice AlternateAgentChoice       `json:"choice"`
			Retry  domain.AlternateAgentRetry `json:"retry"`
			Lines  []TaskLine                 `json:"lines"`
		}{
			kind, move.CommandIdentity, move.TaskID, wireAlternateAgentChoice(*move.Choice), move.Retry,
			wireTaskLines(move.Lines),
		}, nil
	case domain.CommandKindDecision, domain.CommandKindSubmitTask, domain.CommandKindStopTask,
		domain.CommandKindCompleteTask, domain.CommandKindDeleteTask, domain.CommandKindSendWriterMessage:
	}
	return nil, domain.ErrCommandReceiptArms
}
