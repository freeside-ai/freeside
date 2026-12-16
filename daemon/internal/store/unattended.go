package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordUnattendedOperationTransitionSQL = `
INSERT INTO unattended_operation_transitions (state, command_id, reason, occurred_at)
VALUES (?, ?, ?, ?)`
	latestUnattendedOperationTransitionSQL = `
SELECT state, command_id, reason, occurred_at
FROM unattended_operation_transitions ORDER BY id DESC LIMIT 1`
	listOpenAttentionItemsByTypeSQL = `
SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items WHERE item_type = ? AND status = 'open' ORDER BY id`
	listOpenAttentionItemsForRunSQL = `
SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items WHERE subject_run_id = ? AND status = 'open' ORDER BY id`
	listAttentionItemsForRunSQL = `
SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items WHERE subject_run_id = ? ORDER BY id`
	attentionRunBodyLookupSQL = `
SELECT id, item_type, status, subject_run_id, body
FROM attention_items ORDER BY id`
	attentionColumnDivergenceSQL = `
SELECT COUNT(*) FROM attention_items
WHERE item_type <> COALESCE(json_extract(body, '$.type'), '')
   OR status <> COALESCE(json_extract(body, '$.status'), '')
   OR COALESCE(health_posture, '') <> COALESCE(json_extract(body, '$.posture'), '')
   OR COALESCE(subject_run_id, '') <> COALESCE(json_extract(body, '$.subject.run_id'), '')`
	attentionRunColumnDivergenceSQL = `
WITH top_level AS (
    SELECT subject_run_id, item_type, status,
           CASE WHEN json_valid(body) THEN
                COALESCE((
                    SELECT CASE WHEN type = 'object' THEN value ELSE '{}' END
                    FROM json_each(body)
                    WHERE lower(replace(key, 'ſ', 's')) = 'subject'
                    ORDER BY id DESC LIMIT 1
                ), '{}') ELSE '{}' END AS body_subject,
           CASE WHEN json_valid(body) THEN COALESCE((
                SELECT value FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'type'
                ORDER BY id DESC LIMIT 1
           ), '') ELSE '' END AS body_item_type,
           CASE WHEN json_valid(body) THEN COALESCE((
                SELECT value FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'status'
                ORDER BY id DESC LIMIT 1
           ), '') ELSE '' END AS body_status,
           CASE WHEN json_valid(body) THEN EXISTS (
                SELECT 1
                FROM json_each(body) AS subject_member
                JOIN json_each(CASE WHEN subject_member.type = 'object'
                                    THEN subject_member.value ELSE '{}' END) AS run_member
                WHERE lower(replace(subject_member.key, 'ſ', 's')) = 'subject'
                  AND lower(replace(run_member.key, 'ſ', 's')) = 'run_id'
                  AND NULLIF(run_member.value, '') = ?1
           ) ELSE 0 END AS body_mentions_selected_run,
           CASE WHEN json_valid(body) THEN (
                SELECT COUNT(*) FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'subject'
           ) ELSE 0 END AS body_subject_keys,
           CASE WHEN json_valid(body) THEN (
                SELECT COUNT(*) FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'subject' AND key <> 'subject'
           ) ELSE 0 END AS body_subject_aliases,
           CASE WHEN json_valid(body) THEN (
                SELECT COUNT(*) FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'type'
           ) ELSE 0 END AS body_type_keys,
           CASE WHEN json_valid(body) THEN (
                SELECT COUNT(*) FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'type' AND key <> 'type'
           ) ELSE 0 END AS body_type_aliases,
           CASE WHEN json_valid(body) THEN (
                SELECT COUNT(*) FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'status'
           ) ELSE 0 END AS body_status_keys,
           CASE WHEN json_valid(body) THEN (
                SELECT COUNT(*) FROM json_each(body)
                WHERE lower(replace(key, 'ſ', 's')) = 'status' AND key <> 'status'
           ) ELSE 0 END AS body_status_aliases
    FROM attention_items
), bindings AS (
    SELECT subject_run_id, item_type, status, body_item_type, body_status,
           NULLIF((
                SELECT value FROM json_each(body_subject)
                WHERE lower(replace(key, 'ſ', 's')) = 'run_id'
                ORDER BY id DESC LIMIT 1
           ), '') AS body_run_id,
           body_mentions_selected_run,
           body_subject_keys, body_subject_aliases,
           body_type_keys, body_type_aliases,
           body_status_keys, body_status_aliases,
           (SELECT COUNT(*) FROM json_each(body_subject)
            WHERE lower(replace(key, 'ſ', 's')) = 'run_id') AS body_run_id_keys,
           (SELECT COUNT(*) FROM json_each(body_subject)
            WHERE lower(replace(key, 'ſ', 's')) = 'run_id' AND key <> 'run_id') AS body_run_id_aliases
    FROM top_level
)
SELECT COUNT(*) FROM bindings
WHERE (subject_run_id = ?1 OR body_run_id = ?1 OR body_mentions_selected_run)
  AND (COALESCE(subject_run_id, '') <> COALESCE(body_run_id, '')
       OR item_type <> body_item_type
       OR status <> body_status
       OR body_subject_keys > 1
       OR body_subject_aliases > 0
       OR body_type_keys > 1
       OR body_type_aliases > 0
       OR body_status_keys > 1
       OR body_status_aliases > 0
       OR body_run_id_keys > 1
       OR body_run_id_aliases > 0)`
)

var attentionTaskColumnDivergenceSQL = strings.ReplaceAll(attentionRunColumnDivergenceSQL, "run", "task")

const attentionLookupTables = `
CREATE TEMP TABLE IF NOT EXISTS attention_lookup_checks (
    scope TEXT PRIMARY KEY, selection TEXT NOT NULL, epoch TEXT NOT NULL, version_seen INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TEMP TABLE IF NOT EXISTS changed_attention_items (
    scope TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (scope, id)
) WITHOUT ROWID;
CREATE TEMP TRIGGER IF NOT EXISTS attention_insert AFTER INSERT ON main.attention_items BEGIN
    INSERT INTO changed_attention_items SELECT scope, NEW.id FROM attention_lookup_checks WHERE true ON CONFLICT DO NOTHING;
END;
CREATE TEMP TRIGGER IF NOT EXISTS attention_update AFTER UPDATE ON main.attention_items BEGIN
    INSERT INTO changed_attention_items SELECT scope, OLD.id FROM attention_lookup_checks WHERE true ON CONFLICT DO NOTHING;
    INSERT INTO changed_attention_items SELECT scope, NEW.id FROM attention_lookup_checks WHERE true ON CONFLICT DO NOTHING;
END;
CREATE TEMP TRIGGER IF NOT EXISTS attention_delete AFTER DELETE ON main.attention_items BEGIN
    INSERT INTO changed_attention_items SELECT scope, OLD.id FROM attention_lookup_checks WHERE true ON CONFLICT DO NOTHING;
END;`

func (tx *ReadTx) checkAttentionLookup(ctx context.Context, scope, selection string, check func(bool) error) error {
	if !tx.reuseAttentionCheck {
		return check(false)
	}
	if _, err := tx.tx.ExecContext(ctx, attentionLookupTables); err != nil {
		return err
	}
	var incremental, dirty bool
	if err := tx.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM temp.attention_lookup_checks, pragma_data_version
		WHERE scope = ?1 AND selection = ?2 AND version_seen = data_version
		  AND epoch = (SELECT sync_epoch FROM server_state WHERE id = 1)
	), EXISTS (SELECT 1 FROM temp.changed_attention_items WHERE scope = ?1)`, scope, selection).Scan(&incremental, &dirty); err != nil {
		return err
	}
	if incremental && !dirty {
		return nil
	}
	if err := check(incremental); err != nil {
		return err
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT OR REPLACE INTO temp.attention_lookup_checks
		SELECT ?, ?, (SELECT sync_epoch FROM server_state WHERE id = 1), data_version FROM pragma_data_version`, scope, selection); err != nil {
		return err
	}
	_, err := tx.tx.ExecContext(ctx, `DELETE FROM temp.changed_attention_items WHERE scope = ?`, scope)
	return err
}

func (tx *ReadTx) checkClosureLookups(ctx context.Context, closures []TaskWorkflowClosure) error {
	tasks := make([]domain.TaskID, len(closures))
	for i, closure := range closures {
		tasks[i] = closure.TaskID
	}
	key, err := json.Marshal(tasks)
	if err != nil {
		return err
	}
	return tx.checkAttentionLookup(ctx, "closures", string(key), func(changedOnly bool) error {
		for _, task := range tasks {
			if err := tx.checkAttentionTaskLookup(ctx, task, changedOnly); err != nil {
				return err
			}
		}
		return nil
	})
}

func (tx *ReadTx) ListClosureCandidates(ctx context.Context, closures []TaskWorkflowClosure) ([]domain.AttentionItem, error) {
	if err := tx.checkClosureLookups(ctx, closures); err != nil {
		return nil, err
	}
	if err := tx.checkAttentionColumns(ctx); err != nil {
		return nil, fmt.Errorf("list open items: column integrity: %w", err)
	}
	return tx.openAttentionHistory(ctx, `SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items INDEXED BY attention_items_open_by_type
WHERE status = 'open' AND (
    item_type IN (?, ?) OR subject_task_id IN (SELECT task_id FROM task_workflow_closures)
) ORDER BY id`, domain.AttentionEffectProposal, domain.AttentionTaskProposal)
}

const changedAttentionRows = " WHERE id IN (SELECT id FROM temp.changed_attention_items WHERE scope = 'closures')"

var changedTaskColumnDivergenceSQL = strings.Replace(attentionTaskColumnDivergenceSQL,
	"FROM attention_items", "FROM attention_items"+changedAttentionRows, 1)

func (tx *ReadTx) checkAttentionTaskLookup(ctx context.Context, taskID domain.TaskID, changedOnly bool) error {
	columns := attentionTaskColumnDivergenceSQL
	bodies := "SELECT id, item_type, status, subject_task_id, body FROM attention_items"
	if changedOnly {
		columns = changedTaskColumnDivergenceSQL
		bodies += changedAttentionRows
	}
	var divergent int
	if err := tx.tx.QueryRowContext(ctx, columns, taskID).Scan(&divergent); err != nil {
		return fmt.Errorf("list open items for task %q: column integrity: %w", taskID, err)
	}
	if divergent > 0 {
		return fmt.Errorf("list open items for task %q: %d row(s) whose lookup columns diverge from their bodies: %w", taskID, divergent, errRowInconsistent)
	}
	if err := tx.checkAttentionTaskBodyLookup(ctx, taskID, bodies+" ORDER BY id"); err != nil {
		return fmt.Errorf("list open items for task %q: column integrity: %w", taskID, err)
	}
	return nil
}

func (tx *ReadTx) ListOpenAttentionItemRecordsForTask(ctx context.Context, taskID domain.TaskID) ([]domain.AttentionItem, error) {
	if err := tx.checkAttentionTaskLookup(ctx, taskID, false); err != nil {
		return nil, err
	}
	items, err := tx.openAttentionHistory(ctx, `SELECT id, project_id, conversation_id, item_type, status, health_posture, subject_run_id, subject_task_id, readiness_summary, readiness_detail, yield_history, entity_version, as_of_revision, body
FROM attention_items WHERE subject_task_id = ? AND status = 'open' ORDER BY id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("list open items for task %q: %w", taskID, err)
	}
	return items, nil
}

func (tx *ReadTx) openAttentionHistory(ctx context.Context, query string, args ...any) ([]domain.AttentionItem, error) {
	return queryAll(ctx, tx.tx, func(sc scanner) (domain.AttentionItem, error) {
		item, _, err := tx.scanAttentionItemHistory(ctx, sc)
		return item, err
	}, query, args...)
}

func (tx *ReadTx) ListOpenAttentionItemTaskIDs(ctx context.Context, kinds []domain.AttentionType) ([]domain.TaskID, error) {
	selected, err := json.Marshal(kinds)
	if err != nil {
		return nil, fmt.Errorf("list open item tasks: %w", err)
	}
	rows, err := tx.tx.QueryContext(ctx, `
SELECT DISTINCT subject_task_id FROM attention_items
WHERE status = 'open' AND subject_task_id IS NOT NULL AND subject_task_id != ''
  AND item_type IN (SELECT value FROM json_each(?))
ORDER BY subject_task_id`, string(selected))
	if err != nil {
		return nil, fmt.Errorf("list open item tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []domain.TaskID
	for rows.Next() {
		var id domain.TaskID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list open item tasks: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open item tasks: %w", err)
	}
	return ids, nil
}

func (tx *ReadTx) checkAttentionTaskBodyLookup(ctx context.Context, taskID domain.TaskID, query string) error {
	rows, err := tx.tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, itemType, status string
		var subjectTaskID sql.NullString
		var body []byte
		if err := rows.Scan(&id, &itemType, &status, &subjectTaskID, &body); err != nil {
			return err
		}
		var lookup struct {
			Subject domain.Subject       `json:"subject"`
			Type    domain.AttentionType `json:"type"`
			Status  domain.ItemStatus    `json:"status"`
		}
		if err := json.Unmarshal(body, &lookup); err != nil {
			if subjectTaskID.Valid && subjectTaskID.String == string(taskID) {
				return fmt.Errorf("item %q: %w", id, errRowInconsistent)
			}
			continue
		}
		bodyTaskID := ""
		if lookup.Subject.TaskID != nil {
			bodyTaskID = string(*lookup.Subject.TaskID)
		}
		if (!subjectTaskID.Valid || subjectTaskID.String != string(taskID)) && bodyTaskID != string(taskID) {
			continue
		}
		columnTaskID := ""
		if subjectTaskID.Valid {
			columnTaskID = subjectTaskID.String
		}
		if columnTaskID != bodyTaskID || itemType != string(lookup.Type) || status != string(lookup.Status) {
			return fmt.Errorf("item %q: %w", id, errRowInconsistent)
		}
	}
	return rows.Err()
}

func (tx *InternalTx) RecordUnattendedOperationTransition(
	ctx context.Context, transition domain.UnattendedOperationTransition,
) error {
	if err := transition.Validate(); err != nil {
		return fmt.Errorf("record unattended operation transition: %w", err)
	}
	if err := tx.requireTransitionCommand(ctx, transition); err != nil {
		return fmt.Errorf("record unattended operation transition: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordUnattendedOperationTransitionSQL,
		transition.State, *transition.CommandID, transition.Reason,
		formatTime(transition.OccurredAt)); err != nil {
		return fmt.Errorf("record unattended operation transition: %w", err)
	}
	return nil
}

func (tx *ReadTx) requireTransitionCommand(
	ctx context.Context, transition domain.UnattendedOperationTransition,
) error {
	command, _, err := tx.GetCommandSnapshot(ctx, *transition.CommandID)
	if err != nil {
		return fmt.Errorf("transition command %q: %w", *transition.CommandID, err)
	}
	authorizing, ok := transition.State.AuthorizingAction()
	if !ok {
		return fmt.Errorf("unattended operation state %q: %w",
			transition.State, domain.ErrInvalidUnattendedOperationState)
	}
	if command.Action != authorizing {
		return fmt.Errorf("transition %q backed by command %q with action %q: %w",
			transition.State, command.CommandID, command.Action,
			domain.ErrTransitionCommandMismatch)
	}
	return nil
}

func (tx *ReadTx) LatestUnattendedOperationTransition(
	ctx context.Context,
) (domain.UnattendedOperationTransition, bool, error) {
	transition, err := scanUnattendedOperationTransition(
		tx.tx.QueryRowContext(ctx, latestUnattendedOperationTransitionSQL))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.UnattendedOperationTransition{}, false, nil
	case err != nil:
		return domain.UnattendedOperationTransition{}, false,
			fmt.Errorf("latest unattended operation transition: %w", err)
	}
	if err := tx.requireTransitionCommand(ctx, transition); err != nil {
		return domain.UnattendedOperationTransition{}, false,
			fmt.Errorf("latest unattended operation transition: %w", err)
	}
	return transition, true, nil
}

func scanUnattendedOperationTransition(row scanner) (domain.UnattendedOperationTransition, error) {
	var (
		state      string
		commandID  sql.NullString
		reason     string
		occurredAt string
	)
	if err := row.Scan(&state, &commandID, &reason, &occurredAt); err != nil {
		return domain.UnattendedOperationTransition{}, err
	}
	at, err := parseTime(occurredAt)
	if err != nil {
		return domain.UnattendedOperationTransition{}, fmt.Errorf("occurred_at %q: %w", occurredAt, err)
	}
	transition := domain.UnattendedOperationTransition{
		State:      domain.UnattendedOperationState(state),
		Reason:     reason,
		OccurredAt: at,
	}
	if commandID.Valid {
		transition.CommandID = &commandID.String
	}
	if err := transition.Validate(); err != nil {
		return domain.UnattendedOperationTransition{}, err
	}
	return transition, nil
}

func (tx *ReadTx) RequireUnattendedAdmissible(
	ctx context.Context, admission domain.ExecutionAdmission,
) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	if err := tx.RequireUnattendedOperationOpen(ctx); err != nil {
		return fmt.Errorf("admission %q: %w", admission.InvocationID, err)
	}
	return nil
}

func (tx *ReadTx) RequireUnattendedOperationOpen(ctx context.Context) error {
	stop, err := tx.operatorStop(ctx)
	if err != nil {
		return err
	}
	if stop != nil {
		return domain.UnattendedOperationGate{OperatorStop: stop}.Err()
	}
	blocking, err := tx.blockingSystemHealthItems(ctx)
	if err != nil {
		return err
	}
	return domain.UnattendedOperationGate{Blocking: blocking}.Err()
}

func (tx *ReadTx) operatorStop(ctx context.Context) (*domain.UnattendedOperationTransition, error) {
	latest, found, err := tx.LatestUnattendedOperationTransition(ctx)
	if err != nil {
		return nil, err
	}
	if !found || latest.State != domain.UnattendedStopped {
		return nil, nil
	}
	return &latest, nil
}

func (tx *ReadTx) UnattendedOperationGate(ctx context.Context) (domain.UnattendedOperationGate, error) {
	stop, err := tx.operatorStop(ctx)
	if err != nil {
		return domain.UnattendedOperationGate{}, err
	}
	blocking, err := tx.blockingSystemHealthItems(ctx)
	if err != nil {
		return domain.UnattendedOperationGate{}, err
	}
	return domain.UnattendedOperationGate{OperatorStop: stop, Blocking: blocking}, nil
}

func (tx *ReadTx) blockingSystemHealthItems(ctx context.Context) ([]domain.UnattendedBlockingItem, error) {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return nil, err
	}
	var blocking []domain.UnattendedBlockingItem
	policy := tx.admissionPolicy
	backupHealthLoaded := false
	var backupHealthErr error
	for _, item := range items {
		if err := tx.RequireItemWorkflowOpen(ctx, item); err != nil {
			if errors.Is(err, ErrTaskWorkflowClosed) {
				continue
			}
			return nil, err
		}
		if *item.Posture == domain.HealthPostureAdvisory {
			continue
		}
		if item.BlockingSupersession == nil {
			blocking = append(blocking, domain.UnattendedBlockingItem{
				Item: item, Err: fmt.Errorf("item %q: %w", item.ID, domain.ErrBlockingSystemHealth),
			})
			continue
		}
		if !backupHealthLoaded {
			policy.BackupHealth, backupHealthErr = tx.transactionBackupHealth(ctx)
			backupHealthLoaded = true
		}
		if backupHealthErr != nil {
			blocking = append(blocking, domain.UnattendedBlockingItem{
				Item: item, Err: fmt.Errorf("item %q: backup health: %w", item.ID, backupHealthErr),
			})
			continue
		}
		if err := item.BlockingSupersession.Supersedes(policy); err != nil {
			blocking = append(blocking, domain.UnattendedBlockingItem{
				Item: item, Err: fmt.Errorf("item %q: %w: %w", item.ID, domain.ErrBlockingSystemHealth, err),
			})
		}
	}
	return blocking, nil
}

var changedColumnDivergenceSQL = strings.Replace(attentionColumnDivergenceSQL,
	"FROM attention_items", "FROM (SELECT * FROM attention_items WHERE id IN (SELECT id FROM temp.changed_attention_items WHERE scope = 'columns'))", 1)

func (tx *ReadTx) checkAttentionColumns(ctx context.Context) error {
	return tx.checkAttentionLookup(ctx, "columns", "", func(changedOnly bool) error {
		query := attentionColumnDivergenceSQL
		if changedOnly {
			query = changedColumnDivergenceSQL
		}
		var divergent int
		if err := tx.tx.QueryRowContext(ctx, query).Scan(&divergent); err != nil {
			return err
		}
		if divergent > 0 {
			return fmt.Errorf("%d row(s) whose lookup columns diverge from their bodies: %w", divergent, errRowInconsistent)
		}
		return nil
	})
}

func (tx *ReadTx) ListOpenAttentionItems(ctx context.Context, itemType domain.AttentionType) ([]domain.AttentionItem, error) {
	if err := tx.checkAttentionColumns(ctx); err != nil {
		return nil, fmt.Errorf("list open %q items: column integrity: %w", itemType, err)
	}
	return tx.openAttentionSnapshots(ctx, itemType)
}

func (tx *ReadTx) ListAllOpenAttentionItems(ctx context.Context) ([]domain.AttentionItem, error) {
	if err := tx.checkAttentionColumns(ctx); err != nil {
		return nil, fmt.Errorf("list open items: column integrity: %w", err)
	}
	var items []domain.AttentionItem
	for _, kind := range domain.AllAttentionTypes {
		open, err := tx.openAttentionSnapshots(ctx, kind)
		if err != nil {
			return nil, err
		}
		items = append(items, open...)
	}
	return items, nil
}

func (tx *ReadTx) openAttentionSnapshots(ctx context.Context, itemType domain.AttentionType) ([]domain.AttentionItem, error) {
	rows, err := tx.tx.QueryContext(ctx, listOpenAttentionItemsByTypeSQL, itemType)
	if err != nil {
		return nil, fmt.Errorf("list open %q items: %w", itemType, err)
	}
	defer func() { _ = rows.Close() }()
	var items []domain.AttentionItem
	for rows.Next() {
		item, _, err := tx.scanAttentionItemSnapshot(ctx, rows)
		if err != nil {
			return nil, fmt.Errorf("list open %q items: %w", itemType, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open %q items: %w", itemType, err)
	}
	return items, nil
}

var changedRunColumnDivergenceSQL = strings.Replace(attentionRunColumnDivergenceSQL,
	"FROM attention_items", "FROM attention_items WHERE id IN (SELECT id FROM temp.changed_attention_items WHERE scope = 'run')", 1)

func (tx *ReadTx) checkAttentionRunColumnDivergence(ctx context.Context, runID domain.RunID, op string) error {
	return tx.checkAttentionLookup(ctx, "run", string(runID), func(changedOnly bool) error {
		query := attentionRunColumnDivergenceSQL
		if changedOnly {
			query = changedRunColumnDivergenceSQL
		}
		var divergent int
		if err := tx.tx.QueryRowContext(ctx, query, runID).Scan(&divergent); err != nil {
			return fmt.Errorf("%s for run %q: column integrity: %w", op, runID, err)
		}
		if divergent > 0 {
			return fmt.Errorf("%s for run %q: %d row(s) whose lookup columns diverge from their bodies: %w",
				op, runID, divergent, errRowInconsistent)
		}
		return nil
	})
}

func (tx *ReadTx) ListAttentionItemsForRun(
	ctx context.Context, runID domain.RunID,
) ([]Snapshotted[domain.AttentionItem], error) {
	if err := tx.checkAttentionRunColumnDivergence(ctx, runID, "list attention items"); err != nil {
		return nil, err
	}
	items, err := listSnapshotted(ctx, tx, listAttentionItemsForRunSQL,
		func(tx *ReadTx, sc scanner) (domain.AttentionItem, Snapshot, error) {
			return tx.scanAttentionItemSnapshot(ctx, sc)
		}, runID)
	if err != nil {
		return nil, fmt.Errorf("list attention items for run %q: %w", runID, err)
	}
	return items, nil
}

func (tx *ReadTx) ListOpenAttentionItemRecordsForRun(
	ctx context.Context, runID domain.RunID,
) ([]domain.AttentionItem, error) {
	return tx.listOpenAttentionItemsForRun(ctx, runID, func(sc scanner) (domain.AttentionItem, Snapshot, error) {
		return tx.scanAttentionItemHistory(ctx, sc)
	})
}

func (tx *ReadTx) listOpenAttentionItemsForRun(
	ctx context.Context,
	runID domain.RunID,
	scan func(scanner) (domain.AttentionItem, Snapshot, error),
) ([]domain.AttentionItem, error) {
	if err := tx.checkAttentionRunColumnDivergence(ctx, runID, "list open items"); err != nil {
		return nil, err
	}
	if err := tx.checkAttentionRunBodyLookup(ctx, runID); err != nil {
		return nil, fmt.Errorf("list open items for run %q: column integrity: %w", runID, err)
	}
	rows, err := tx.tx.QueryContext(ctx, listOpenAttentionItemsForRunSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list open items for run %q: %w", runID, err)
	}
	defer func() { _ = rows.Close() }()
	var items []domain.AttentionItem
	for rows.Next() {
		item, _, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("list open items for run %q: %w", runID, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open items for run %q: %w", runID, err)
	}
	return items, nil
}

func (tx *ReadTx) checkAttentionRunBodyLookup(ctx context.Context, runID domain.RunID) error {
	rows, err := tx.tx.QueryContext(ctx, attentionRunBodyLookupSQL)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			id           string
			itemType     string
			status       string
			subjectRunID sql.NullString
			body         []byte
		)
		if err := rows.Scan(&id, &itemType, &status, &subjectRunID, &body); err != nil {
			return err
		}
		var lookup struct {
			Subject domain.Subject       `json:"subject"`
			Type    domain.AttentionType `json:"type"`
			Status  domain.ItemStatus    `json:"status"`
		}
		if err := json.Unmarshal(body, &lookup); err != nil {
			if subjectRunID.Valid && subjectRunID.String == string(runID) {
				return fmt.Errorf("item %q: %w", id, errRowInconsistent)
			}
			continue
		}
		bodyRunID := ""
		if lookup.Subject.RunID != nil {
			bodyRunID = string(*lookup.Subject.RunID)
		}
		if (!subjectRunID.Valid || subjectRunID.String != string(runID)) && bodyRunID != string(runID) {
			continue
		}
		columnRunID := ""
		if subjectRunID.Valid {
			columnRunID = subjectRunID.String
		}
		if columnRunID != bodyRunID || itemType != string(lookup.Type) || status != string(lookup.Status) {
			return fmt.Errorf("item %q: %w", id, errRowInconsistent)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return nil
}
