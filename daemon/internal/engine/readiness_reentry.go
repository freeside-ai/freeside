package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func StartReadinessReentry(
	ctx context.Context, tx *store.WriteTx, item domain.AttentionItem, gate ProjectReadinessGate,
) (bool, error) {
	fact := item.ReadinessInvalidation
	if item.Type != domain.AttentionReadyForFinalReview ||
		item.Status != domain.StatusSuperseded || fact == nil ||
		item.Subject.Type != domain.SubjectRun || item.Subject.RunID == nil {
		return false, nil
	}
	switch fact.Reason {
	case domain.ReadinessInvalidationHeadChanged:
	case domain.ReadinessInvalidationBaseAdvanced, domain.ReadinessInvalidationRetargeted,
		domain.ReadinessInvalidationIdentityChanged:
		return false, nil
	}
	runID := *item.Subject.RunID
	if err := tx.RequireIncompletePublication(ctx, runID); err != nil {
		if errors.Is(err, store.ErrPublicationCompleted) {
			return false, nil
		}
		return false, err
	}
	if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, runID); err != nil {
		if workflowAdvancementFenced(err) {
			return false, nil
		}
		return false, err
	}
	current, err := tx.CurrentProductionReadyItemID(ctx, runID)
	if err != nil {
		return false, err
	}
	if current != item.ID {
		return false, nil
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, item.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	latest, err := tx.LatestReviewRecord(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if latest.HeadSHA != binding.HeadSHA {
		return false, nil
	}
	failure, err := tx.LatestReviewFailure(ctx, runID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if err == nil && failure.Round > latest.Round {
		return false, nil
	}
	reentry := domain.PublicationSuccessorReentry{Reason: fact.Reason}
	switch fact.Reason {
	case domain.ReadinessInvalidationHeadChanged:
		if fact.Bound != binding.HeadSHA || latest.BaseSHA == "" {
			return false, nil
		}
		reentry.BaseSHA, reentry.HeadSHA = latest.BaseSHA, fact.Observed
	case domain.ReadinessInvalidationBaseAdvanced, domain.ReadinessInvalidationRetargeted,
		domain.ReadinessInvalidationIdentityChanged:
		return false, nil
	}
	successor := domain.PublicationSuccessor{
		Version:                 domain.PublicationReentryVersion,
		RunID:                   runID,
		PredecessorItemID:       item.ID,
		PriorReviewInvocationID: latest.InvocationID,
		ReviewRound:             latest.Round + 1,
		Origin:                  domain.PublicationSuccessorReadinessInvalidation,
		Reentry:                 &reentry,
	}
	task := newReentryTask(item.ProjectID, successor)
	if err := task.validate(); err != nil {
		return false, nil
	}
	if err := requireProjectReady(ctx, gate, &tx.ReadTx, item.ProjectID); err != nil {
		return false, fmt.Errorf("readiness re-entry: %w", err)
	}
	if err := tx.RecordPublicationSuccessor(ctx, successor); err != nil {
		return false, fmt.Errorf("record readiness re-entry authority: %w", err)
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return false, err
	}
	entry, _, err := tx.EnqueueOutbox(
		ctx, successor.TaskKey(), KindProductionPublicationRequested, payload)
	if err != nil {
		return false, err
	}
	if entry.Kind != KindProductionPublicationRequested || !bytes.Equal(entry.Payload, payload) {
		return false, fmt.Errorf("readiness re-entry task disagrees with stored row: %w",
			domain.ErrImmutableTransition)
	}
	return true, nil
}
