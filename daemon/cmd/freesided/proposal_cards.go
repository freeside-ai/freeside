package main

import (
	"context"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const proposalCardsVersion = "freeside-proposal-cards-v1"

type proposalCards struct {
	Version      string                   `json:"version"`
	AsOfRevision int64                    `json:"as_of_revision"`
	AsOf         time.Time                `json:"as_of"`
	Cards        []proposalCard           `json:"cards"`
	RefusedRows  []systemHealthRefusedRow `json:"refused_rows"`
}

type proposalCard struct {
	ItemID            domain.ItemID               `json:"item_id"`
	Type              *domain.AttentionType       `json:"type"`
	ProjectID         *domain.ProjectID           `json:"project_id"`
	Status            *domain.ItemStatus          `json:"status"`
	CreatedAt         *time.Time                  `json:"created_at"`
	RequestedDecision []domain.Action             `json:"requested_decision"`
	InstanceID        *domain.ProposalInstanceID  `json:"instance_id"`
	Kind              *domain.EffectKind          `json:"kind"`
	SubjectHandle     *domain.OpaqueSubjectHandle `json:"subject_handle"`
	RunID             *domain.RunID               `json:"run_id"`
	TaskID            *domain.TaskID              `json:"task_id"`
	Merge             *domain.ProspectiveMerge    `json:"merge"`
	Decision          *proposalCardDecision       `json:"decision"`
	SnoozedUntil      *time.Time                  `json:"snoozed_until"`
	Error             *taskRecordError            `json:"error"`
}

type proposalCardDecision struct {
	CommandID      string         `json:"command_id"`
	Action         domain.Action  `json:"action"`
	SelectedDigest *domain.Digest `json:"selected_digest"`
	DecidedAt      time.Time      `json:"decided_at"`
}

func (c proposalCards) hasErrorKind(kind taskRecordErrorKind) bool {
	for _, row := range c.RefusedRows {
		if row.Error.Kind == kind {
			return true
		}
	}
	return cardsHaveErrorKind(c.Cards, kind)
}

func cardsHaveErrorKind(cards []proposalCard, kind taskRecordErrorKind) bool {
	for _, card := range cards {
		if card.Error != nil && card.Error.Kind == kind {
			return true
		}
	}
	return false
}

func readProposalCardsFrom(ctx context.Context, st *store.Store) (proposalCards, error) {
	var cards proposalCards
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		cards, err = readProposalCards(ctx, tx, time.Now().UTC())
		return err
	})
	return cards, err
}

func readProposalCards(ctx context.Context, tx *store.ReadTx, asOf time.Time) (proposalCards, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return proposalCards{}, err
	}
	rows, err := tx.ListAttentionItemRows(ctx)
	if err != nil {
		return proposalCards{}, err
	}
	cards := proposalCards{
		Version: proposalCardsVersion, AsOfRevision: state.Revision, AsOf: asOf,
		Cards: []proposalCard{}, RefusedRows: []systemHealthRefusedRow{},
	}
	for _, row := range rows {
		if row.Err != nil {
			cards.RefusedRows = append(cards.RefusedRows, systemHealthRefusedRow{ID: row.ID, Error: newTaskRecordError(row.Err)})
			continue
		}
		item := *row.Item
		if (item.Type != domain.AttentionTaskProposal && item.Type != domain.AttentionEffectProposal) ||
			item.Status != domain.StatusOpen {
			continue
		}
		cards.Cards = append(cards.Cards, projectProposalCard(ctx, tx, item))
	}
	return cards, nil
}

func readProposalCard(ctx context.Context, tx *store.ReadTx, id domain.ItemID) proposalCard {
	item, err := tx.GetAttentionItem(ctx, id)
	if err != nil {
		return proposalCard{ItemID: id, Error: newTaskRecordError(err)}
	}
	return projectProposalCard(ctx, tx, item)
}

func projectProposalCard(ctx context.Context, tx *store.ReadTx, item domain.AttentionItem) proposalCard {
	card := proposalCard{
		ItemID: item.ID, Type: &item.Type, ProjectID: &item.ProjectID, Status: &item.Status,
		CreatedAt: item.CreatedAt, RequestedDecision: item.RequestedDecision,
	}
	instance, proposal, err := tx.ProposalForItem(ctx, item.ID)
	if err != nil {
		card.Error = newTaskRecordError(err)
		return card
	}
	handle, err := store.ProposalSubjectHandle(proposal)
	if err != nil {
		card.Error = newTaskRecordError(err)
		return card
	}
	card.InstanceID, card.Kind, card.SubjectHandle = &instance.ID, &proposal.Kind, &handle
	declaration, _, err := tx.ResolveProposalSubject(ctx, handle)
	if err != nil {
		card.Error = newTaskRecordError(err)
		return card
	}
	card.RunID = &declaration.RunID
	run, err := tx.GetRun(ctx, declaration.RunID)
	if err != nil {
		card.Error = newTaskRecordError(err)
		return card
	}
	card.TaskID = &run.TaskID
	if card.Merge, err = tx.ProspectiveMergeForItem(ctx, item.ID); err != nil {
		card.Error = newTaskRecordError(err)
		return card
	}
	decision, err := tx.ProposalDecisionForInstance(ctx, instance.ID)
	if err != nil {
		card.Error = newTaskRecordError(err)
		return card
	}
	if decision != nil {
		card.Decision = &proposalCardDecision{
			CommandID: decision.CommandID, Action: decision.Action,
			SelectedDigest: decision.SelectedDigest, DecidedAt: decision.DecidedAt,
		}
	}
	if card.SnoozedUntil, err = tx.ProposalSnoozeUntil(ctx, item.ID); err != nil {
		card.Error = newTaskRecordError(err)
	}
	return card
}
