package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const quotaParkReattemptReason = "Provider quota window exhausted; resume after its reset."

func quotaRefusalPool(
	ctx context.Context, tx *store.ReadTx, invocationID domain.InvocationID,
) (domain.UsagePoolID, bool, error) {
	_, pool, found, err := admittedPool(ctx, tx, invocationID)
	return pool, found, err
}

func admittedPool(
	ctx context.Context, tx *store.ReadTx, invocationID domain.InvocationID,
) (admission domain.ExecutionAdmission, pool domain.UsagePoolID, found bool, err error) {
	admission, err = tx.GetExecutionAdmissionRecord(ctx, invocationID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.ExecutionAdmission{}, "", false, nil
	}
	if err != nil {
		return domain.ExecutionAdmission{}, "", false, err
	}
	if admission.AuthIdentityID == nil {
		return admission, "", false, nil
	}
	identity, err := tx.GetAuthIdentity(ctx, *admission.AuthIdentityID)
	if errors.Is(err, store.ErrNotFound) {
		return admission, "", false, nil
	}
	if err != nil {
		return domain.ExecutionAdmission{}, "", false, err
	}
	return admission, identity.EffectiveUsagePool(), true, nil
}

func quotaParkHold(
	ctx context.Context, tx *store.WriteTx, selection *AgentSelection, run domain.Run,
	terminal productionTerminalRecord, now time.Time,
) (*domain.QuotaWindowHold, error) {
	refusal := terminal.QuotaRefusal
	if terminal.Status != exec.StatusFailed || terminal.Cause != domain.FailureCauseQuota || refusal == nil ||
		terminal.InvocationID != productionInvocationID(run.ID) {
		return nil, nil
	}
	pool, found, err := quotaRefusalPool(ctx, &tx.ReadTx, terminal.InvocationID)
	if err != nil || !found {
		return nil, err
	}
	record, err := tx.GetPoolUsageObservation(ctx, pool)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	resetsAt := refusal.ResetsAt
	if resetsAt == nil {
		resetsAt = record.ReadingReset(refusal.Window, now)
	}
	if resetsAt == nil || !resetsAt.After(now) {
		return nil, nil
	}
	err = tx.RecordWindowRefusalMark(ctx, pool, domain.RefusalMark{
		Window: refusal.Window, InvocationID: terminal.InvocationID, ResetsAt: resetsAt, SetAt: now,
	}, now)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if record, err = tx.GetPoolUsageObservation(ctx, pool); err != nil {
		return nil, err
	}
	mark, marked := record.ExhaustedWindowMark(refusal.Window, now)
	if !marked || mark.ResetsAt == nil {
		return nil, nil
	}
	if parkable, err := productionAttemptParkable(ctx, tx, run); err != nil || !parkable {
		return nil, err
	}
	offers, err := parkedTaskOffers(ctx, &tx.ReadTx, selection, run.TaskID, terminal.InvocationID, now)
	if err != nil {
		return nil, err
	}
	return &domain.QuotaWindowHold{Pool: pool, ExhaustedMark: mark, AlternateAgents: offers}, nil
}

func parkedTaskOffers(
	ctx context.Context, tx *store.ReadTx, selection *AgentSelection, taskID domain.TaskID,
	refused domain.InvocationID, now time.Time,
) ([]domain.AlternateAgentOffer, error) {
	if selection == nil {
		return nil, nil
	}
	return selection.alternateAgentOffers(ctx, tx, parkedTaskFailure(taskID, refused), now)
}

func parkedTaskFailure(taskID domain.TaskID, refused domain.InvocationID) alternateAgentFailure {
	return alternateAgentFailure{
		taskID: taskID, role: domain.RoleImplementer, cause: domain.FailureCauseQuota,
		invocationID: refused, policyOnly: true,
	}
}

func productionAttemptParkable(ctx context.Context, tx *store.WriteTx, run domain.Run) (bool, error) {
	if run.CampaignID == "" || run.TaskID == "" {
		return false, nil
	}
	latest, err := tx.LatestProductionAttempt(ctx, run.CampaignID)
	if err != nil {
		return false, err
	}
	if latest.ImplementationRunID != run.ID {
		return false, nil
	}
	if err := tx.RequireRunWorkflowOpen(ctx, run.ID); errors.Is(err, store.ErrTaskWorkflowClosed) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return false, err
	}
	return task.Cancellation == nil, nil
}

func parkProductionAttempt(
	ctx context.Context, tx *store.WriteTx, run domain.Run, hold domain.QuotaWindowHold, now time.Time,
) error {
	next, _, err := reattemptProductionRunTx(ctx, tx, ProductionReattemptSpec{
		ParentRunID: run.ID, Reason: quotaParkReattemptReason,
	})
	if err != nil {
		return fmt.Errorf("park run %q: %w", run.ID, err)
	}
	return recordRunHold(ctx, tx, next.Run.Run.ID, next.Run.InvocationID,
		domain.HoldQuotaWindowExhausted, holdDetail{quotaWindow: &hold}, now)
}

func (e *Engine) requireQuotaWindowReset(
	ctx context.Context, run domain.Run, invocationID domain.InvocationID,
) error {
	if run.AttemptReason != quotaParkReattemptReason || invocationID != productionInvocationID(run.ID) {
		return nil
	}
	now := time.Now().UTC()
	return e.store.Read(ctx, func(tx *store.ReadTx) error {
		parent, err := tx.GetRun(ctx, run.ParentRunID)
		if err != nil {
			return err
		}
		parentInvocation := productionInvocationID(parent.ID)
		entry, err := tx.GetInbox(ctx, string(parentInvocation))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("parked run %q parent terminal: %w", run.ID, err)
		}
		terminal, err := decodeProductionTerminal(entry, parent)
		if err != nil {
			return err
		}
		if terminal.QuotaRefusal == nil {
			return nil
		}
		pool, found, err := quotaRefusalPool(ctx, tx, parentInvocation)
		if err != nil || !found {
			return err
		}
		record, err := tx.GetPoolUsageObservation(ctx, pool)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		mark, marked := record.ExhaustedWindowMark(terminal.QuotaRefusal.Window, now)
		if !marked || mark.ResetsAt == nil {
			return nil
		}
		selection := e.agentSelection()
		if moved, err := implementerMovedOffPool(ctx, tx, selection, run.ID, pool); err != nil || moved {
			return err
		}
		offers, err := parkedTaskOffers(ctx, tx, selection, run.TaskID, parentInvocation, now)
		if err != nil {
			return err
		}
		return &QuotaWindowExhaustedError{Hold: domain.QuotaWindowHold{
			Pool: pool, ExhaustedMark: mark, AlternateAgents: offers,
		}}
	})
}

func implementerMovedOffPool(
	ctx context.Context, tx *store.ReadTx, selection *AgentSelection, runID domain.RunID, refused domain.UsagePoolID,
) (bool, error) {
	if selection == nil {
		return false, nil
	}
	line, found, err := RunTaskLine(ctx, tx, selection.Tree, runID, domain.RoleImplementer)
	if err != nil || !found {
		return false, nil
	}
	candidate, ok, err := lineRoute(ctx, tx, line)
	if err != nil || !ok {
		return false, err
	}
	return candidate.pool != refused, nil
}

func (e *Engine) agentSelection() *AgentSelection {
	if e.admission == nil {
		return nil
	}
	return e.admission.environment.Agents
}
