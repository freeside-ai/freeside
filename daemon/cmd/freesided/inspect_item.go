package main

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const attentionItemReadVersion = "freeside-attention-item-v1"

type attentionItemRead struct {
	Version           string                     `json:"version"`
	AsOfRevision      int64                      `json:"as_of_revision"`
	ID                domain.ItemID              `json:"id"`
	Error             *taskRecordError           `json:"error"`
	Type              *domain.AttentionType      `json:"type"`
	Status            *domain.ItemStatus         `json:"status"`
	RunID             *domain.RunID              `json:"run_id"`
	CreatedAt         *time.Time                 `json:"created_at"`
	Reason            *string                    `json:"reason"`
	RequestedDecision []domain.Action            `json:"requested_decision"`
	Recommendation    *domain.Recommendation     `json:"recommendation"`
	ConversationID    *domain.ConversationID     `json:"conversation_id"`
	AgentQuestion     *domain.AgentQuestionFacts `json:"agent_question"`
}

func (r attentionItemRead) hasErrorKind(kind taskRecordErrorKind) bool {
	return r.Error != nil && r.Error.Kind == kind
}

func readAttentionItemFrom(ctx context.Context, st *store.Store, id domain.ItemID) (attentionItemRead, error) {
	var out attentionItemRead
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		out, err = readAttentionItem(ctx, tx, id)
		return err
	})
	return out, err
}

func readAttentionItem(ctx context.Context, tx *store.ReadTx, id domain.ItemID) (attentionItemRead, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return attentionItemRead{}, err
	}
	out := attentionItemRead{Version: attentionItemReadVersion, AsOfRevision: state.Revision, ID: id}
	item, err := tx.GetAttentionItem(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return attentionItemRead{}, err
	case err != nil:
		out.Error = newTaskRecordError(err)
		return out, nil
	}
	out.Type, out.Status, out.RunID, out.CreatedAt = &item.Type, &item.Status, item.Subject.RunID, item.CreatedAt
	out.Reason = &item.Reason
	out.RequestedDecision = append([]domain.Action{}, item.RequestedDecision...)
	out.Recommendation, out.ConversationID, out.AgentQuestion = item.Recommendation, item.ConversationID, item.AgentQuestion
	return out, nil
}
