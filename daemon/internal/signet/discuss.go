package signet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const kindAgentInvocationRequested = string(domain.AgentInvocationRequestedKind)

const MaxRequestChangesMessageBytes = domain.MaxSpecRevisionCommentBytes

const (
	MaxAnswerMessageBytes         = domain.MaxSpecRevisionCommentBytes
	MaxReturnFeedbackMessageBytes = domain.MaxSpecRevisionCommentBytes
)

const MaxDiscussCommandIDBytes = 256

const MaxRequestChangesCommandIDBytes = MaxDiscussCommandIDBytes

const MaxAdjudicateFindingsCommandIDBytes = MaxDiscussCommandIDBytes

const AgentInvocationRequestedKind = kindAgentInvocationRequested

type invocationRequest struct {
	InvocationID   domain.InvocationID   `json:"invocation_id"`
	ConversationID domain.ConversationID `json:"conversation_id"`
	ItemID         domain.ItemID         `json:"item_id"`
	ItemVersion    int                   `json:"item_version"`
}

func (s *Service) validateCommandContent(command domain.Command) error {
	_, kind := actionOutcome(command.Action)
	if command.Action == domain.ActionStartWithChanges {
		if command.Message == "" || len(command.Message) > domain.MaxEffectProposalBytes || len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrInvalidProposalDecisionPayload)
		}
		var revision TaskProposalRevisionInput
		if err := strictjson.Decode([]byte(command.Message), &revision,
			strictjson.RejectInvalidUTF8, domain.MaxEffectProposalBytes); err != nil {
			return fmt.Errorf("action %q: %w: %w", command.Action, ErrInvalidProposalDecisionPayload, err)
		}
		if err := revision.validate(); err != nil {
			return fmt.Errorf("action %q: %w: %w", command.Action, ErrInvalidProposalDecisionPayload, err)
		}
		return nil
	}
	if command.Action == domain.ActionApproveWithChanges {
		if command.Message == "" || len(command.Message) > domain.MaxEffectProposalBytes || len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrInvalidProposalDecisionPayload)
		}
		var revision EffectProposalRevisionInput
		if err := strictjson.Decode([]byte(command.Message), &revision,
			strictjson.RejectInvalidUTF8, domain.MaxEffectProposalBytes); err != nil {
			return fmt.Errorf("action %q: %w: %w", command.Action, ErrInvalidProposalDecisionPayload, err)
		}
		return nil
	}
	if command.Action == domain.ActionRetryWithAlternateAgent {
		if command.Message == "" || len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrInvalidAlternateAgentDecisionPayload)
		}
		return nil
	}
	if command.Action == domain.ActionSnooze {
		until, err := time.Parse(time.RFC3339Nano, command.Message)
		if err != nil || until.Location() != time.UTC || len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrInvalidProposalDecisionPayload)
		}
		return nil
	}
	if command.Action == domain.ActionChooseAlternativeRoute || command.Action == domain.ActionAdjudicateFindings {
		if command.Action == domain.ActionAdjudicateFindings && len(command.CommandID) > MaxAdjudicateFindingsCommandIDBytes {
			return fmt.Errorf("action %q command id is %d bytes: %w",
				command.Action, len(command.CommandID), domain.ErrClaimTextTooLarge)
		}
		if len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrContentNotAllowed)
		}
		decode := func(message string) error { _, err := decodeAlternativeChoices(message); return err }
		if command.Action == domain.ActionAdjudicateFindings {
			decode = func(message string) error { _, err := decodeFindingRoutes(message); return err }
		}
		if err := decode(command.Message); err != nil {
			return fmt.Errorf("action %q: %w", command.Action, err)
		}
		return nil
	}
	if command.Action == domain.ActionAcceptRecommendedRoute {
		if command.Message != "" || len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrContentNotAllowed)
		}
		return nil
	}
	if command.Action == domain.ActionRequestChanges {
		if len(command.CommandID) > MaxRequestChangesCommandIDBytes {
			return fmt.Errorf("action %q command id is %d bytes: %w",
				command.Action, len(command.CommandID), domain.ErrClaimTextTooLarge)
		}
		if strings.TrimSpace(command.Message) == "" {
			return fmt.Errorf("action %q: %w", command.Action, ErrMessageRequired)
		}
		if len(command.Message) > MaxRequestChangesMessageBytes {
			return fmt.Errorf("action %q message is %d bytes: %w",
				command.Action, len(command.Message), domain.ErrClaimTextTooLarge)
		}
		if len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrContentNotAllowed)
		}
		return nil
	}
	if command.Action == domain.ActionAnswerAndRetry ||
		command.Action == domain.ActionAnswerWithoutRetry ||
		command.Action == domain.ActionReturnToAgent {
		if len(command.CommandID) > MaxRequestChangesCommandIDBytes {
			return fmt.Errorf("action %q command id is %d bytes: %w",
				command.Action, len(command.CommandID), domain.ErrClaimTextTooLarge)
		}
		if strings.TrimSpace(command.Message) == "" {
			return fmt.Errorf("action %q: %w", command.Action, ErrMessageRequired)
		}
		limit := MaxAnswerMessageBytes
		if command.Action == domain.ActionReturnToAgent {
			limit = MaxReturnFeedbackMessageBytes
		}
		if len(command.Message) > limit {
			return fmt.Errorf("action %q message is %d bytes: %w",
				command.Action, len(command.Message), domain.ErrClaimTextTooLarge)
		}
		if len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrContentNotAllowed)
		}
		return nil
	}
	if kind != outcomeDiscusses && kind != outcomeRetriesWithCapabilities {
		if command.Message != "" || len(command.Attachments) > 0 {
			return fmt.Errorf("action %q: %w", command.Action, ErrContentNotAllowed)
		}
		return nil
	}
	if len(command.CommandID) > MaxDiscussCommandIDBytes {
		return fmt.Errorf("action %q command id is %d bytes: %w",
			command.Action, len(command.CommandID), domain.ErrClaimTextTooLarge)
	}
	if command.Message == "" {
		return fmt.Errorf("action %q: %w", command.Action, ErrMessageRequired)
	}
	for _, digest := range command.Attachments {
		stored, err := s.hasAttachment(digest)
		if err != nil {
			return err
		}
		if !stored {
			return fmt.Errorf("attachment %q: %w", digest, ErrAttachmentNotStored)
		}
	}
	return nil
}

func (s *Service) applyDiscuss(ctx context.Context, tx *store.WriteTx, command domain.Command, item domain.AttentionItem, snap store.Snapshot) error {
	if item.Subject.RunID != nil {
		run, err := tx.GetRun(ctx, *item.Subject.RunID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(ctx, run.TaskID)
		if err != nil {
			return err
		}
		if task.Cancellation != nil {
			return store.ErrTaskCancellationFenced
		}
	}
	conversation := domain.Conversation{
		ID:     domain.ConversationID("conv-" + string(item.ID)),
		Status: domain.ConversationIdle,
	}
	if item.ConversationID != nil {
		existing, err := tx.GetConversation(ctx, *item.ConversationID)
		if err != nil {
			return fmt.Errorf("conversation %q: %w", *item.ConversationID, err)
		}
		conversation = existing
	}
	if conversation.Status == domain.ConversationAwaitingAgent {
		return &AgentPendingError{CommandID: command.CommandID, Item: item, Snapshot: snap}
	}
	completionPending, err := findingAdjudicationCompletionPending(
		ctx, tx, item, conversation, command.CommandID)
	if err != nil {
		return err
	}
	if completionPending {
		return &AgentPendingError{CommandID: command.CommandID, Item: item, Snapshot: snap}
	}

	message, err := domain.NewMessage(
		domain.MessageID("msg-user-"+command.CommandID), conversation.ID,
		domain.AuthorUser, command.Message, command.Attachments, s.now().UTC(),
	)
	if err != nil {
		return err
	}
	conversation, stamped := conversation.Append(message)
	conversation.Status = domain.ConversationAwaitingAgent
	if err := tx.PutConversation(ctx, conversation); err != nil {
		return err
	}

	next := item
	next.ItemVersion++
	next.ConversationID = &conversation.ID
	if err := tx.PutAttentionItem(ctx, next); err != nil {
		return err
	}

	invocation, err := domain.NewAgentInvocation(
		domain.InvocationID("inv-"+command.CommandID), nil, &conversation.ID, stamped.Sequence,
	)
	if err != nil {
		return err
	}
	if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
		return err
	}

	payload, err := json.Marshal(invocationRequest{
		InvocationID: invocation.ID, ConversationID: conversation.ID,
		ItemID: next.ID, ItemVersion: next.ItemVersion,
	})
	if err != nil {
		return err
	}
	if _, _, err := tx.EnqueueOutbox(ctx, string(invocation.ID), kindAgentInvocationRequested, payload); err != nil {
		return err
	}
	return nil
}

func findingAdjudicationCompletionPending(
	ctx context.Context, tx *store.WriteTx, item domain.AttentionItem,
	conversation domain.Conversation, currentCommandID string,
) (bool, error) {
	if item.Type != domain.AttentionFindingAdjudication {
		return false, nil
	}
	commands, err := tx.ListCommandsForItem(ctx, item.ID)
	if err != nil {
		return false, err
	}
	for _, command := range commands {
		if command.Action != domain.ActionDiscuss || command.CommandID == currentCommandID {
			continue
		}
		invocationID := domain.InvocationID("inv-" + command.CommandID)
		intent, err := tx.GetOutbox(ctx, string(invocationID))
		if err != nil {
			return false, err
		}
		request, err := domain.DecodeConversationInvocationIntent(intent.Payload)
		if err != nil {
			return false, err
		}
		invocation, err := tx.GetAgentInvocation(ctx, invocationID)
		if err != nil {
			return false, err
		}
		if intent.Kind != kindAgentInvocationRequested || intent.IdempotencyKey != string(invocationID) ||
			request.InvocationID != invocationID || request.ItemID != item.ID ||
			request.ConversationID != conversation.ID || invocation.ConversationID == nil ||
			*invocation.ConversationID != conversation.ID ||
			invocation.ThroughSequence != request.ItemVersion-1 {
			return false, domain.ErrParentKeyMismatch
		}
		if invocation.ThroughSequence >= len(conversation.Messages) {
			continue
		}
		reply := conversation.Messages[invocation.ThroughSequence]
		if reply.ID != domain.MessageID("msg-agent-"+string(invocationID)) ||
			reply.Author != domain.AuthorAgent || reply.Sequence != invocation.ThroughSequence+1 {
			return false, domain.ErrParentKeyMismatch
		}
		if !intent.Dispatched() && !intent.Quarantined() {
			return true, nil
		}
	}
	return false, nil
}

func validateAnswerRoute(command domain.Command, item domain.AttentionItem) error {
	routed := command.Action == domain.ActionAnswerAndRetry &&
		item.Type == domain.AttentionAgentQuestion && item.AgentQuestion != nil &&
		item.AgentQuestion.Stage == domain.StageNameImplementation
	if !routed {
		if command.AnswerRoute != nil {
			return fmt.Errorf("action %q answer_route: %w", command.Action, ErrContentNotAllowed)
		}
		return nil
	}
	if command.AnswerRoute == nil {
		return fmt.Errorf("action %q: %w", command.Action, ErrAnswerRouteRequired)
	}
	return nil
}

func validateQuestionAnswers(command domain.Command, item domain.AttentionItem) error {
	if command.QuestionAnswers == nil {
		return nil
	}
	if item.Type != domain.AttentionAgentQuestion || item.AgentQuestion == nil {
		return fmt.Errorf("action %q question_answers on %q: %w", command.Action, item.Type, ErrContentNotAllowed)
	}
	if err := domain.ValidateQuestionAnswers(command.QuestionAnswers, *item.AgentQuestion); err != nil {
		return fmt.Errorf("action %q: %w", command.Action, err)
	}
	return nil
}
