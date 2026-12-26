package signet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runAdmissionFacts(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) ([]domain.InvocationAdmissionFacts, error) {
	executions, err := tx.ListRunExecutionAdmissionRecords(ctx, runID)
	if err != nil {
		return nil, err
	}
	return runAdmissionFactsWithExecutions(ctx, tx, runID, executions)
}

func runAdmissionFactsWithExecutions(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, executions []domain.ExecutionAdmission,
) ([]domain.InvocationAdmissionFacts, error) {
	reviews, err := tx.ListRunReviewAdmissions(ctx, runID)
	if err != nil {
		return nil, err
	}
	facts := make([]domain.InvocationAdmissionFacts, 0, len(executions)+len(reviews))
	writers := make([]domain.InvocationAdmissionFacts, 0, len(executions))
	for _, admission := range executions {
		role, err := admittedWriterRole(ctx, tx, admission)
		if err != nil {
			return nil, fmt.Errorf("admission %q role: %w", admission.InvocationID, err)
		}
		admitted := domain.AdmittedFactsOfExecution(admission, role)
		facts = append(facts, admitted)
		if slices.Contains(domain.WritingRoles, role) {
			writers = append(writers, admitted)
		}
	}
	slices.SortFunc(writers, domain.CompareAdmissionFacts)
	for _, review := range reviews {
		facts = append(facts, domain.AdmittedFactsOfReview(review, writerLineageAt(writers, review.AdmittedAt)))
	}
	slices.SortFunc(facts, domain.CompareAdmissionFacts)
	return facts, nil
}

func writerLineageAt(writers []domain.InvocationAdmissionFacts, at time.Time) map[domain.RoleName]string {
	lineage := make(map[domain.RoleName]string, len(domain.WritingRoles))
	for _, writer := range writers {
		if writer.AdmittedAt.After(at) {
			break
		}
		lineage[*writer.Role] = ""
		if writer.LineageGroup != nil {
			lineage[*writer.Role] = *writer.LineageGroup
		}
	}
	return lineage
}

func admittedWriterRole(
	ctx context.Context, tx *store.ReadTx, admission domain.ExecutionAdmission,
) (domain.RoleName, error) {
	entry, err := tx.GetOutbox(ctx, string(admission.InvocationID))
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := domain.AuthenticateInvocationDispatchIntent(domain.InvocationDispatchIntent{
		Kind: entry.Kind, IdempotencyKey: entry.IdempotencyKey, Payload: entry.Payload,
	}, admission.InvocationID, admission.RunID, admission.StageID); err != nil {
		return "", err
	}
	switch domain.InvocationIntentKind(entry.Kind) {
	case domain.ProductionInvocationRequestedKind:
		return domain.RoleImplementer, nil
	case domain.RemediationInvocationRequestedKind, domain.OperatorFeedbackInvocationRequestedKind:
		return domain.RoleRemediator, nil
	case domain.SpecificationInvocationRequestedKind, domain.SpecificationDiscussionRequestedKind:
		return domain.RoleSpecifier, nil
	case domain.AgentInvocationRequestedKind:
		return "", nil
	}
	return "", nil
}

const timingProbe5053 = 5053
