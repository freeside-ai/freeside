package signet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const kindAgentCompletion = "agent_completion"

type AgentReply struct {
	Body        string
	Attachments []domain.Digest
}

func AuthenticateAgentCompletion(
	ctx context.Context, tx *store.ReadTx, invocationID domain.InvocationID, reply AgentReply,
) error {
	accepted, err := ReconstructAgentCompletion(ctx, tx, invocationID)
	if err != nil {
		return err
	}
	if accepted.Body != reply.Body || !slices.Equal(accepted.Attachments, reply.Attachments) {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func ReconstructAgentCompletion(
	ctx context.Context, tx *store.ReadTx, invocationID domain.InvocationID,
) (AgentReply, error) {
	entry, err := tx.GetInbox(ctx, string(invocationID))
	if err != nil {
		return AgentReply{}, err
	}
	var accepted struct {
		InvocationID domain.InvocationID `json:"invocation_id"`
		Body         string              `json:"body"`
		Attachments  []domain.Digest     `json:"attachments"`
	}
	if entry.Kind != kindAgentCompletion || entry.IdempotencyKey != string(invocationID) ||
		strictjson.Decode(entry.Payload, &accepted, strictjson.RejectInvalidUTF8, strictjson.NoLimit) != nil ||
		accepted.InvocationID != invocationID {
		return AgentReply{}, domain.ErrParentKeyMismatch
	}
	invocation, err := tx.GetAgentInvocation(ctx, invocationID)
	if err != nil {
		return AgentReply{}, err
	}
	if invocation.ConversationID == nil {
		return AgentReply{}, domain.ErrParentKeyMismatch
	}
	conversation, err := tx.GetConversation(ctx, *invocation.ConversationID)
	if err != nil {
		return AgentReply{}, err
	}
	wantMessageID := domain.MessageID("msg-agent-" + string(invocationID))
	matches := 0
	for _, message := range conversation.Messages {
		if message.ID != wantMessageID {
			continue
		}
		if message.Author != domain.AuthorAgent ||
			message.Sequence != invocation.ThroughSequence+1 ||
			message.Body != accepted.Body ||
			!slices.Equal(message.Attachments, accepted.Attachments) {
			return AgentReply{}, domain.ErrParentKeyMismatch
		}
		matches++
	}
	if matches != 1 {
		return AgentReply{}, domain.ErrParentKeyMismatch
	}
	return AgentReply{Body: accepted.Body, Attachments: slices.Clone(accepted.Attachments)}, nil
}

var errCompletionReplay = errors.New("agent completion already accepted")

type acceptOptions struct {
	preCommitGate func(context.Context, *store.ReadTx) error
}

type AcceptOption func(*acceptOptions) error

func WithPreCommitGate(gate func(context.Context, *store.ReadTx) error) AcceptOption {
	return func(opts *acceptOptions) error {
		if gate == nil {
			return errors.New("nil pre-commit gate")
		}
		opts.preCommitGate = gate
		return nil
	}
}

func (s *Service) AcceptAgentCompletion(
	ctx context.Context,
	invocationID domain.InvocationID,
	reply AgentReply,
	opts ...AcceptOption,
) error {
	if invocationID == "" {
		return fmt.Errorf("accept completion: invocation id: %w", domain.ErrEmptyID)
	}
	options := acceptOptions{}
	for _, opt := range opts {
		if opt == nil {
			return fmt.Errorf("accept completion %q: nil option", invocationID)
		}
		if err := opt(&options); err != nil {
			return fmt.Errorf("accept completion %q: option: %w", invocationID, err)
		}
	}

	payload, err := json.Marshal(struct {
		InvocationID domain.InvocationID `json:"invocation_id"`
		Body         string              `json:"body"`
		Attachments  []domain.Digest     `json:"attachments"`
	}{invocationID, reply.Body, reply.Attachments})
	if err != nil {
		return fmt.Errorf("accept completion %q: %w", invocationID, err)
	}

	err = s.store.Write(ctx, func(tx *store.WriteTx) error {
		_, inserted, err := tx.RecordInbox(ctx, string(invocationID), kindAgentCompletion, payload)
		if err != nil {
			return err
		}
		if !inserted {
			return errCompletionReplay
		}
		if options.preCommitGate != nil {
			if err := options.preCommitGate(ctx, &tx.ReadTx); err != nil {
				return err
			}
		}

		for _, digest := range reply.Attachments {
			stored, err := s.hasAttachment(digest)
			if err != nil {
				return err
			}
			if !stored {
				return fmt.Errorf("attachment %q: %w", digest, ErrAttachmentNotStored)
			}
		}

		invocation, err := tx.GetAgentInvocation(ctx, invocationID)
		if err != nil {
			return fmt.Errorf("invocation %q: %w", invocationID, err)
		}
		if invocation.ConversationID == nil {
			return fmt.Errorf("invocation %q carries no conversation binding: %w", invocationID, domain.ErrEmptyField)
		}
		conversation, err := tx.GetConversation(ctx, *invocation.ConversationID)
		if err != nil {
			return fmt.Errorf("conversation %q: %w", *invocation.ConversationID, err)
		}

		message, err := domain.NewMessage(
			domain.MessageID("msg-agent-"+string(invocationID)), conversation.ID,
			domain.AuthorAgent, reply.Body, reply.Attachments, s.now().UTC(),
		)
		if err != nil {
			return err
		}
		conversation, _ = conversation.Append(message)
		conversation.Status = domain.ConversationIdle
		if err := tx.PutConversation(ctx, conversation); err != nil {
			return err
		}

		item, err := itemByConversation(ctx, tx, conversation.ID)
		if err != nil {
			return err
		}
		if err := tx.RequireItemWorkflowOpen(ctx, item); err != nil {
			if errors.Is(err, store.ErrTaskWorkflowClosed) {
				return nil
			}
			return err
		}
		if item.Status != domain.StatusOpen {
			return nil
		}
		next := item
		next.ItemVersion++
		return tx.PutAttentionItem(ctx, next)
	})
	if err != nil && !errors.Is(err, errCompletionReplay) {
		return fmt.Errorf("accept completion %q: %w", invocationID, err)
	}
	return nil
}

func itemByConversation(ctx context.Context, tx *store.WriteTx, id domain.ConversationID) (domain.AttentionItem, error) {
	items, err := tx.ListAttentionItems(ctx)
	if err != nil {
		return domain.AttentionItem{}, err
	}
	for _, snapshotted := range items {
		item := snapshotted.Value
		if item.ConversationID != nil && *item.ConversationID == id {
			return item, nil
		}
	}
	return domain.AttentionItem{}, fmt.Errorf("no item bound to conversation %q: %w", id, store.ErrNotFound)
}
