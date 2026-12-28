package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *WriteTx) RecordCommandReceipt(ctx context.Context, receipt domain.CommandReceipt) (Snapshot, error) {
	if err := receipt.Validate(); err != nil {
		return Snapshot{}, fmt.Errorf("record command receipt: %w", err)
	}
	commandID := receipt.CommandID()
	if err := tx.RequireCommandIDFree(ctx, commandID); err != nil {
		return Snapshot{}, fmt.Errorf("record command receipt: %w", err)
	}
	body, err := encodeCommandReceipt(receipt)
	if err != nil {
		return Snapshot{}, fmt.Errorf("record command receipt %q: %w", commandID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, `INSERT INTO client_command_receipts VALUES (?, ?, ?, ?)`,
		commandID, receipt.Kind(), tx.asOfRevision, body); err != nil {
		return Snapshot{}, fmt.Errorf("record command receipt %q: %w", commandID, err)
	}
	return Snapshot{EntityVersion: 1, AsOfRevision: tx.asOfRevision}, nil
}

func (tx *WriteTx) RequireCommandIDFree(ctx context.Context, commandID string) error {
	if err := tx.rejectRecordedCommandID(ctx, commandID); err != nil {
		return err
	}
	for _, query := range []string{
		`SELECT body FROM commands WHERE command_id = ?`,
		`SELECT body FROM task_submission_commands WHERE command_id = ?`,
	} {
		if body, err := tx.existingBody(ctx, query, commandID); err != nil {
			return fmt.Errorf("command %q: %w", commandID, err)
		} else if body != nil {
			return fmt.Errorf("command %q: %w", commandID, ErrImmutableConflict)
		}
	}
	return tx.rejectTaskCommandID(ctx, commandID)
}

func (tx *ReadTx) GetCommandReceipt(ctx context.Context, commandID string) (domain.CommandReceipt, Snapshot, error) {
	var (
		kind domain.CommandKind
		body []byte
	)
	snap := Snapshot{EntityVersion: 1}
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT kind, as_of_revision, body FROM client_command_receipts WHERE command_id = ?`, commandID).
		Scan(&kind, &snap.AsOfRevision, &body); err != nil {
		return domain.CommandReceipt{}, Snapshot{}, notFoundOr(err)
	}
	receipt, err := decodeCommandReceipt(kind, body)
	if err != nil {
		return domain.CommandReceipt{}, Snapshot{}, fmt.Errorf("command receipt %q: %w: %w", commandID, errRowInconsistent, err)
	}
	return receipt, snap, nil
}

func (tx *WriteTx) rejectRecordedCommandID(ctx context.Context, commandID string) error {
	if body, err := tx.existingBody(ctx,
		`SELECT body FROM client_command_receipts WHERE command_id = ?`, commandID); err != nil {
		return err
	} else if body != nil {
		return fmt.Errorf("command %q: %w", commandID, ErrImmutableConflict)
	}
	for _, query := range []string{
		`SELECT command_id FROM operator_messages WHERE command_id = ?`,
		`SELECT command_id FROM task_delete_commands WHERE command_id = ?`,
	} {
		if held, err := tx.existingBody(ctx, query, commandID); err != nil {
			return err
		} else if held != nil {
			return fmt.Errorf("command %q: %w", commandID, ErrImmutableConflict)
		}
	}
	return nil
}

func encodeCommandReceipt(receipt domain.CommandReceipt) (string, error) {
	switch receipt.Kind() {
	case domain.CommandKindRefreshUsage:
		return encode(receipt.UsageRefresh)
	case domain.CommandKindReassignCollector:
		return encode(receipt.CollectorReassignment)
	case domain.CommandKindSetPoolLimit:
		return encode(receipt.PoolLimitChange)
	case domain.CommandKindChangeTaskLine:
		return encode(receipt.TaskLineChange)
	case domain.CommandKindSetRoutingPolicy:
		return encode(receipt.RoutingPolicyChange)
	case domain.CommandKindMoveParkedTask:
		return encode(receipt.ParkedTaskMove)
	case domain.CommandKindControlAutomation:
		return encode(receipt.AutomationControl)
	case domain.CommandKindSetWorkflowPolicy:
		return encode(receipt.WorkflowPolicyChange)
	case domain.CommandKindDecision, domain.CommandKindSubmitTask, domain.CommandKindStopTask,
		domain.CommandKindCompleteTask, domain.CommandKindDeleteTask, domain.CommandKindSendWriterMessage:
	}
	return "", domain.ErrCommandReceiptArms
}

func decodeCommandReceipt(kind domain.CommandKind, body []byte) (domain.CommandReceipt, error) {
	switch kind {
	case domain.CommandKindRefreshUsage:
		arm, err := decode[domain.UsageRefreshReceipt](body)
		return domain.CommandReceipt{UsageRefresh: &arm}, err
	case domain.CommandKindReassignCollector:
		arm, err := decode[domain.CollectorReassignmentReceipt](body)
		return domain.CommandReceipt{CollectorReassignment: &arm}, err
	case domain.CommandKindSetPoolLimit:
		arm, err := decode[domain.PoolLimitChangeReceipt](body)
		return domain.CommandReceipt{PoolLimitChange: &arm}, err
	case domain.CommandKindChangeTaskLine:
		arm, err := decode[domain.TaskLineChangeReceipt](body)
		return domain.CommandReceipt{TaskLineChange: &arm}, err
	case domain.CommandKindSetRoutingPolicy:
		arm, err := decode[domain.RoutingPolicyChangeReceipt](body)
		return domain.CommandReceipt{RoutingPolicyChange: &arm}, err
	case domain.CommandKindMoveParkedTask:
		arm, err := decode[domain.ParkedTaskMoveReceipt](body)
		return domain.CommandReceipt{ParkedTaskMove: &arm}, err
	case domain.CommandKindControlAutomation:
		arm, err := decode[domain.AutomationControlReceipt](body)
		return domain.CommandReceipt{AutomationControl: &arm}, err
	case domain.CommandKindSetWorkflowPolicy:
		arm, err := decode[domain.WorkflowPolicyChangeReceipt](body)
		return domain.CommandReceipt{WorkflowPolicyChange: &arm}, err
	case domain.CommandKindDecision, domain.CommandKindSubmitTask, domain.CommandKindStopTask,
		domain.CommandKindCompleteTask, domain.CommandKindDeleteTask, domain.CommandKindSendWriterMessage:
	}
	return domain.CommandReceipt{}, fmt.Errorf("kind %q: %w", kind, domain.ErrInvalidCommandKind)
}
