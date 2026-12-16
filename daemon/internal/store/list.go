package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Snapshotted[T any] struct {
	Value    T
	Snapshot Snapshot
}

const listRunsSQL = `
SELECT id, project_id, task_id, policy_digest, campaign_id, attempt_number, attempt_reason,
       parent_run_id, entity_version, as_of_revision, body
FROM runs ORDER BY id`

func (tx *ReadTx) ListRuns(ctx context.Context) ([]Snapshotted[domain.Run], error) {
	runs, err := listSnapshotted(ctx, tx, listRunsSQL,
		func(tx *ReadTx, sc scanner) (domain.Run, Snapshot, error) {
			return tx.scanRunSnapshot(ctx, sc)
		})
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	return runs, nil
}

const listConversationsSQL = `
SELECT id, entity_version, as_of_revision, body
FROM conversations ORDER BY id`

const getConversationSQL = `
SELECT id, entity_version, as_of_revision, body
FROM conversations WHERE id = ?`

func (tx *ReadTx) ListConversations(ctx context.Context) ([]Snapshotted[domain.Conversation], error) {
	conversations, err := listSnapshotted(ctx, tx, listConversationsSQL, (*ReadTx).scanConversationSnapshot)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	return conversations, nil
}

func (tx *ReadTx) GetConversationSnapshot(ctx context.Context, id domain.ConversationID) (Snapshotted[domain.Conversation], error) {
	conversation, snap, err := tx.scanConversationSnapshot(tx.tx.QueryRowContext(ctx, getConversationSQL, id))
	if err != nil {
		return Snapshotted[domain.Conversation]{}, fmt.Errorf("get conversation %q: %w", id, notFoundOr(err))
	}
	return Snapshotted[domain.Conversation]{Value: conversation, Snapshot: snap}, nil
}

const listAttentionItemsSQL = `
SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items ORDER BY id`

type attentionDetail struct {
	epoch    int
	digest   string
	body     []byte
	findings sql.NullString
	opened   sql.NullString
	revision sql.NullInt64
}

func (tx *ReadTx) loadAttentionDetails(ctx context.Context) error {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT s.item_id, s.epoch, s.digest, s.body, r.finding_ids, v.first_opened_at, v.as_of_revision
FROM attention_decision_surfaces s
LEFT JOIN review_dispute_rows r ON r.item_id = s.item_id
LEFT JOIN attention_item_views v ON v.item_id = s.item_id AND v.decision_surface_digest = s.digest`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	details := make(map[domain.ItemID]attentionDetail)
	for rows.Next() {
		var id domain.ItemID
		var d attentionDetail
		if err := rows.Scan(&id, &d.epoch, &d.digest, &d.body, &d.findings, &d.opened, &d.revision); err != nil {
			return err
		}
		details[id] = d
	}
	if err := rows.Err(); err != nil {
		return err
	}
	tx.attentionDetails = details
	return nil
}

func (tx *ReadTx) ListAttentionItems(ctx context.Context) ([]Snapshotted[domain.AttentionItem], error) {
	if tx.taskReads != nil && tx.attentionDetails == nil {
		if err := tx.loadAttentionDetails(ctx); err != nil {
			return nil, fmt.Errorf("list attention details: %w", err)
		}
	}
	items, err := listSnapshotted(ctx, tx, listAttentionItemsSQL,
		func(tx *ReadTx, sc scanner) (domain.AttentionItem, Snapshot, error) {
			return tx.scanAttentionItemSnapshot(ctx, sc)
		})
	if err != nil {
		return nil, fmt.Errorf("list attention items: %w", err)
	}
	return items, nil
}

type AttentionItemRow struct {
	ID            domain.ItemID
	SubjectTaskID *domain.TaskID
	SubjectRunID  *domain.RunID
	Item          *domain.AttentionItem
	Snapshot      Snapshot
	Err           error
}

func (tx *ReadTx) ListAttentionItemRows(ctx context.Context) ([]AttentionItemRow, error) {
	out, err := queryAll(ctx, tx.tx, func(s scanner) (AttentionItemRow, error) {
		columns, err := scanAttentionItemColumns(s)
		if err != nil {
			return AttentionItemRow{}, err
		}
		row := AttentionItemRow{ID: domain.ItemID(columns.id)}
		item, snap, err := tx.reconstructAttentionItemSnapshot(ctx, columns)
		if err != nil {
			row.Err = err
			if columns.subjectTaskID.Valid {
				row.SubjectTaskID = new(domain.TaskID(columns.subjectTaskID.String))
			}
			if columns.subjectRunID.Valid {
				row.SubjectRunID = new(domain.RunID(columns.subjectRunID.String))
			}
		} else {
			row.Item, row.Snapshot = &item, snap
			row.SubjectTaskID, row.SubjectRunID = item.Subject.TaskID, item.Subject.RunID
		}
		return row, nil
	}, listAttentionItemsSQL)
	if err != nil {
		return nil, fmt.Errorf("list attention item rows: %w", err)
	}
	if out == nil {
		return []AttentionItemRow{}, nil
	}
	return out, nil
}

const listAttentionDeliveriesSQL = `
SELECT item_id, device_id, channel, attempt, entity_version, as_of_revision, body
FROM attention_deliveries ORDER BY item_id, device_id, channel, attempt`

const listAttentionDeliveriesForItemSQL = `
SELECT item_id, device_id, channel, attempt, entity_version, as_of_revision, body
FROM attention_deliveries WHERE item_id = ? ORDER BY device_id, channel, attempt`

func (tx *ReadTx) ListAttentionDeliveries(ctx context.Context) ([]Snapshotted[domain.AttentionDelivery], error) {
	deliveries, err := listSnapshotted(ctx, tx, listAttentionDeliveriesSQL, (*ReadTx).scanAttentionDeliverySnapshot)
	if err != nil {
		return nil, fmt.Errorf("list attention deliveries: %w", err)
	}
	return deliveries, nil
}

func (tx *ReadTx) ListAttentionDeliveriesForItem(ctx context.Context, itemID domain.ItemID) ([]Snapshotted[domain.AttentionDelivery], error) {
	deliveries, err := listSnapshotted(ctx, tx, listAttentionDeliveriesForItemSQL, (*ReadTx).scanAttentionDeliverySnapshot, itemID)
	if err != nil {
		return nil, fmt.Errorf("list attention deliveries for item %q: %w", itemID, err)
	}
	return deliveries, nil
}

func (tx *ReadTx) ListCommandsForItem(ctx context.Context, itemID domain.ItemID) ([]domain.Command, error) {
	if itemID == "" {
		return nil, fmt.Errorf("list commands for item: %w", domain.ErrEmptyID)
	}
	ids, err := queryAll(ctx, tx.tx, scanCommandID,
		`SELECT command_id FROM commands WHERE item_id = ? ORDER BY command_id`, itemID)
	if err != nil {
		return nil, fmt.Errorf("list commands for item %q: %w", itemID, err)
	}
	commands := make([]domain.Command, 0, len(ids))
	for _, id := range ids {
		command, err := tx.GetCommand(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("list commands for item %q: %w", itemID, err)
		}
		if command.ItemID != itemID {
			return nil, fmt.Errorf("list commands for item %q returned %q: %w",
				itemID, command.ItemID, errRowInconsistent)
		}
		commands = append(commands, command)
	}
	return commands, nil
}

func scanCommandID(s scanner) (string, error) {
	var id string
	err := s.Scan(&id)
	return id, err
}

func (tx *ReadTx) ListCommandsForActions(
	ctx context.Context, actions ...domain.Action,
) ([]domain.Command, error) {
	if len(actions) == 0 {
		return nil, nil
	}
	for _, action := range actions {
		if !slices.Contains(domain.AllActions, action) {
			return nil, fmt.Errorf("list commands for actions: invalid action %q", action)
		}
	}
	actionSet, err := json.Marshal(actions)
	if err != nil {
		return nil, fmt.Errorf("list commands for actions: %w", err)
	}
	ids, err := queryAll(ctx, tx.tx, scanCommandID, `
SELECT command_id FROM commands
WHERE action IN (SELECT value FROM json_each(?))
ORDER BY command_id`, actionSet)
	if err != nil {
		return nil, fmt.Errorf("list commands for actions: %w", err)
	}
	commands := make([]domain.Command, 0, len(ids))
	for _, id := range ids {
		command, err := tx.GetCommand(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("list commands for actions: %w", err)
		}
		if !slices.Contains(actions, command.Action) {
			return nil, fmt.Errorf("list commands for actions returned %q: %w",
				command.Action, errRowInconsistent)
		}
		commands = append(commands, command)
	}
	return commands, nil
}

func listSnapshotted[T any](ctx context.Context, tx *ReadTx, query string, scan func(*ReadTx, scanner) (T, Snapshot, error), args ...any) ([]Snapshotted[T], error) {
	out, err := queryAll(ctx, tx.tx, func(s scanner) (Snapshotted[T], error) {
		value, snap, err := scan(tx, s)
		return Snapshotted[T]{Value: value, Snapshot: snap}, err
	}, query, args...)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return []Snapshotted[T]{}, nil
	}
	return out, nil
}
