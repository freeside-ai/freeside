package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type externalReviewReentryPlan struct {
	item      domain.AttentionItem
	successor domain.PublicationSuccessor
	task      productionPublicationTask
}

func planExternalReviewReentry(
	ctx context.Context, tx *store.ReadTx, itemID domain.ItemID,
) (*externalReviewReentryPlan, error) {
	item, err := tx.GetAttentionItem(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if item.Type != domain.AttentionReadyForFinalReview || item.Status != domain.StatusOpen ||
		item.Subject.Type != domain.SubjectRun || item.Subject.RunID == nil {
		return nil, nil
	}
	runID := *item.Subject.RunID
	binding, err := tx.GetReadyItemPRBinding(ctx, item.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	findings, err := tx.ListExternalFindings(ctx, runID)
	if err != nil {
		return nil, err
	}
	findings = slices.DeleteFunc(findings, func(finding domain.Finding) bool {
		return finding.External.HeadSHA != binding.HeadSHA
	})
	if len(findings) == 0 {
		return nil, nil
	}
	profile, err := tx.LatestTrustProfile(ctx, binding.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	findings = slices.DeleteFunc(findings, func(finding domain.Finding) bool {
		_, listed := profile.ExternalReviewAuthorityFor(
			finding.External.Forge, finding.External.ReviewerAccountID, finding.External.ReviewerLogin)
		return !listed
	})
	if len(findings) == 0 {
		return nil, nil
	}
	if err := tx.RequireIncompletePublication(ctx, runID); err != nil {
		if errors.Is(err, store.ErrPublicationCompleted) {
			return nil, nil
		}
		return nil, err
	}
	if err := requireTaskExecutionOpen(ctx, tx, runID); err != nil {
		if workflowAdvancementFenced(err) {
			return nil, nil
		}
		return nil, err
	}
	chain, err := tx.PublicationSuccessorChain(ctx, runID)
	if err != nil {
		return nil, err
	}
	current := domain.ProductionReadyItemID(runID)
	taskKey := productionPublicationTaskKey(runID)
	answered := make(map[domain.FindingID]bool)
	for _, sealed := range chain {
		current, taskKey = sealed.ReadyItemID(), sealed.TaskKey()
		if sealed.ExternalFindingID != "" {
			answered[sealed.ExternalFindingID] = true
		}
	}
	if current != item.ID {
		return nil, nil
	}
	owner, err := tx.GetOutbox(ctx, taskKey)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && !owner.Dispatched() {
		return nil, nil
	}
	dispositions, err := tx.ListExternalFindingDispositions(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, disposition := range dispositions {
		answered[disposition.FindingID] = true
	}
	latest, err := tx.LatestReviewRecord(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if latest.HeadSHA != binding.HeadSHA || latest.BaseSHA == "" {
		return nil, nil
	}
	failure, err := tx.LatestReviewFailure(ctx, runID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && failure.Round > latest.Round {
		return nil, nil
	}
	foreign, err := tx.ReadyHeadIsForeign(ctx, item.ID)
	if err != nil || foreign {
		return nil, err
	}
	var trigger *domain.Finding
	for _, finding := range findings {
		if answered[finding.ID] {
			continue
		}
		admitted, err := tx.GetAdmittedExternalFinding(ctx, finding.ID)
		if errors.Is(err, domain.ErrExternalReviewNotAdmitted) {
			continue
		}
		if err != nil {
			return nil, err
		}
		trigger = &admitted
		break
	}
	if trigger == nil {
		return nil, nil
	}
	successor := domain.PublicationSuccessor{
		Version:                 domain.PublicationExternalReviewVersion,
		RunID:                   runID,
		PredecessorItemID:       item.ID,
		PriorReviewInvocationID: latest.InvocationID,
		ReviewRound:             latest.Round + 1,
		Origin:                  domain.PublicationSuccessorExternalReview,
		Reentry: &domain.PublicationSuccessorReentry{
			BaseSHA: latest.BaseSHA, HeadSHA: binding.HeadSHA,
		},
		ExternalFindingID:      trigger.ID,
		AdmittingProfileDigest: profile.ProfileDigest,
	}
	task := newReentryTask(item.ProjectID, successor)
	if err := task.validate(); err != nil {
		return nil, nil
	}
	return &externalReviewReentryPlan{item: item, successor: successor, task: task}, nil
}

func ExternalReviewReentryDue(
	ctx context.Context, tx *store.ReadTx, itemID domain.ItemID,
) (bool, error) {
	plan, err := planExternalReviewReentry(ctx, tx, itemID)
	return plan != nil, err
}

func StartExternalReviewReentry(
	ctx context.Context, tx *store.WriteTx, itemID domain.ItemID, gate ProjectReadinessGate,
) (bool, error) {
	plan, err := planExternalReviewReentry(ctx, &tx.ReadTx, itemID)
	if err != nil || plan == nil {
		return false, err
	}
	if err := requireProjectReady(ctx, gate, &tx.ReadTx, plan.item.ProjectID); err != nil {
		return false, fmt.Errorf("external review re-entry: %w", err)
	}
	item := plan.item
	item.ItemVersion++
	item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
		"Superseded when an external reviewer's finding started a re-entry cycle.", nil)
	if err != nil {
		return false, fmt.Errorf("withdraw ready item for external review: %w", err)
	}
	if err := tx.PutAttentionItem(ctx, item); err != nil {
		return false, fmt.Errorf("withdraw ready item for external review: %w", err)
	}
	if err := tx.RecordPublicationSuccessor(ctx, plan.successor); err != nil {
		return false, fmt.Errorf("record external review re-entry authority: %w", err)
	}
	payload, err := json.Marshal(plan.task)
	if err != nil {
		return false, err
	}
	entry, _, err := tx.EnqueueOutbox(
		ctx, plan.successor.TaskKey(), KindProductionPublicationRequested, payload)
	if err != nil {
		return false, err
	}
	if entry.Kind != KindProductionPublicationRequested || !bytes.Equal(entry.Payload, payload) {
		return false, fmt.Errorf("external review re-entry task disagrees with stored row: %w",
			domain.ErrImmutableTransition)
	}
	return true, nil
}
