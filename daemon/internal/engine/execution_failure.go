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

func executionOutcomeStatus(status exec.Status) (domain.ExecutionOutcomeStatus, error) {
	switch status {
	case exec.StatusFailed:
		return domain.ExecutionOutcomeFailed, nil
	case exec.StatusCanceled:
		return domain.ExecutionOutcomeCanceled, nil
	case exec.StatusGone:
		return domain.ExecutionOutcomeLost, nil
	case exec.StatusPending, exec.StatusRunning, exec.StatusCompleted, exec.StatusBlocked:
		return "", fmt.Errorf("execution status %q has no failure outcome", status)
	}
	return "", fmt.Errorf("unknown execution status %q", status)
}

func executionFailureFacts(
	ctx context.Context,
	tx *store.WriteTx,
	invocationID domain.InvocationID,
	status exec.Status,
	summary string,
	cause domain.FailureCause,
	recordedAt time.Time,
	stage domain.StageName,
	role domain.RoleName,
) (*domain.ExecutionFailureFacts, error) {
	admission, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	mapped, err := executionOutcomeStatus(status)
	if err != nil {
		return nil, err
	}
	outcome, err := tx.GetExecutionOutcomeRecord(ctx, invocationID)
	if err == nil {
		if outcome.Status != mapped {
			return nil, fmt.Errorf("execution outcome %q disagrees with terminal status: %w",
				invocationID, domain.ErrParentKeyMismatch)
		}
		return failureFactsOf(ctx, tx, outcome, stage, admittedFacts(admission, role))
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if _, exportErr := tx.GetExecutionExportRecord(ctx, invocationID); exportErr == nil {
		return nil, nil
	} else if !errors.Is(exportErr, store.ErrNotFound) {
		return nil, exportErr
	}
	if mapped == domain.ExecutionOutcomeLost {
		summary = ""
	}
	outcome = domain.ExecutionOutcome{
		InvocationID: invocationID, AdmissionID: admission.ID,
		Status: mapped, Summary: summary, Cause: domain.CanonicalFailureCause(mapped, cause),
		RecordedAt: recordedAt,
	}
	if err := tx.RecordExecutionOutcome(ctx, outcome); err != nil {
		return nil, err
	}
	return failureFactsOf(ctx, tx, outcome, stage, admittedFacts(admission, role))
}

func failureFactsOf(
	ctx context.Context, tx *store.WriteTx, outcome domain.ExecutionOutcome,
	stage domain.StageName, admitted *domain.InvocationAdmissionFacts,
) (*domain.ExecutionFailureFacts, error) {
	facts := &domain.ExecutionFailureFacts{
		Outcome: outcome.Status, Cause: outcome.Cause, Stage: stage, InvocationID: outcome.InvocationID,
		Admitted: admitted, CheckFailure: outcome.CheckFailure,
		RetryOutlook: domain.DecideRetryOutlook(stage, outcome.Status, outcome.Cause, outcome.CheckFailure),
	}
	if outcome.Status == domain.ExecutionOutcomeFailed && outcome.Cause == domain.FailureCauseExportRejected {
		rejection, err := tx.GetExportRejection(ctx, outcome.InvocationID)
		switch {
		case err == nil:
			projected := domain.NewExportRejectionFacts(rejection)
			facts.ExportRejection = &projected
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}
	return facts, nil
}

func admittedFacts(admission domain.ExecutionAdmission, role domain.RoleName) *domain.InvocationAdmissionFacts {
	facts := domain.AdmittedFactsOfExecution(admission, role)
	return &facts
}

func interpretationFailureFacts(
	ctx context.Context,
	tx *store.ReadTx,
	invocationID domain.InvocationID,
	cause domain.InterpretationFailureCause,
	stage domain.StageName,
) (*domain.InterpretationFailureFacts, error) {
	if _, err := tx.GetExecutionAdmissionRecord(ctx, invocationID); errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if _, err := tx.GetExecutionExportRecord(ctx, invocationID); errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return &domain.InterpretationFailureFacts{Cause: cause, Stage: stage, InvocationID: invocationID}, nil
}

func failureTranscriptClaims(ctx context.Context, tx *store.WriteTx, facts *domain.ExecutionFailureFacts) ([]domain.AgentClaim, error) {
	if facts == nil || facts.Outcome != domain.ExecutionOutcomeFailed {
		return nil, nil
	}
	claims, err := tx.GetAgentClaims(ctx, facts.InvocationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var retained []domain.AgentClaim
	for _, claim := range claims {
		if claim.Label != "agent-transcript" {
			continue
		}
		if claim.Provenance.ProducerInvocationID != facts.InvocationID ||
			claim.Provenance.SensitivityClass != domain.SensitivitySensitive ||
			claim.Provenance.HeadBinding != domain.HeadIndependent || claim.Text != nil {
			return nil, fmt.Errorf("failure transcript disagrees with invocation: %w", domain.ErrParentKeyMismatch)
		}
		retained = append(retained, claim)
	}
	return retained, nil
}
