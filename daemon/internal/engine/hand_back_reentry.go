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

type handBackReentryPlan struct {
	item      *domain.AttentionItem
	successor domain.PublicationSuccessor
	projectID domain.ProjectID
}

func planHandBackReentry(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, head string,
) (*handBackReentryPlan, error) {
	if head == "" {
		return nil, nil
	}
	findings, err := tx.ListExternalFindings(ctx, runID)
	if err != nil {
		return nil, err
	}
	findings = slices.DeleteFunc(findings, func(finding domain.Finding) bool {
		return finding.External == nil || finding.External.HeadSHA != head || !finding.External.OnConversationThread()
	})
	published, err := tx.PublishedProductionReadyItemID(ctx, runID)
	if err != nil {
		return nil, err
	}
	binding, err := tx.GetReadyItemPRBinding(ctx, published)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slot, reserved, err := tx.RepairSlot(ctx, binding.RepositoryID, binding.PRNumber)
	if err != nil {
		return nil, err
	}
	internal := reserved && slot.Occurrence != ""
	if slot.Parked || slot.Removal != "" || (internal && (slot.Confirmation == "" || slot.Consumed)) || (!internal && len(findings) == 0) {
		return nil, nil
	}
	if internal {
		if _, err = tx.InternalHandBack(ctx, slot.Confirmation, binding, head, true); err != nil {
			return nil, err
		}
	}
	pull, err := tx.LatestPullMergeFact(ctx, binding.RepositoryID, binding.PRNumber)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if pull.State != domain.PullRequestOpen || pull.Merged || pull.HeadSHA != head || pull.BaseRef != binding.BaseRef {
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
	handedBack := false
	for _, sealed := range chain {
		current, taskKey = sealed.ReadyItemID(), sealed.TaskKey()
		if sealed.ExternalFindingID != "" {
			answered[sealed.ExternalFindingID] = true
		}
		handedBack = handedBack || sealed.HandsBack()
	}
	owner, err := tx.GetOutbox(ctx, taskKey)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && !owner.Dispatched() {
		return nil, nil
	}
	var open *domain.AttentionItem
	item, err := tx.GetAttentionItem(ctx, current)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return nil, err
	case item.Type != domain.AttentionReadyForFinalReview:
		return nil, nil
	case item.Status == domain.StatusOpen:
		open = &item
	}
	if handedBack || internal {
		items, err := tx.ListOpenAttentionItemRecordsForRun(ctx, runID)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(items, store.ReworkCycleEnding) {
			return nil, nil
		}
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
	failure, err := tx.LatestReviewFailure(ctx, runID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil && failure.Round > latest.Round {
		return nil, nil
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if internal {
		return &handBackReentryPlan{item: open, projectID: run.ProjectID, successor: domain.PublicationSuccessor{
			Version: domain.PublicationInternalHandBackVersion, RunID: runID, PredecessorItemID: current,
			PriorReviewInvocationID: latest.InvocationID, ReviewRound: latest.Round + 1, Origin: domain.PublicationSuccessorInternalHandBack,
			Reentry: &domain.PublicationSuccessorReentry{HeadSHA: head}, HandBackConfirmation: slot.Confirmation,
		}}, nil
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
	profile, err := tx.LatestTrustProfile(ctx, binding.Repo)
	if err != nil {
		return nil, err
	}
	successor := domain.PublicationSuccessor{
		Version:                 domain.PublicationHandBackVersion,
		RunID:                   runID,
		PredecessorItemID:       current,
		PriorReviewInvocationID: latest.InvocationID,
		ReviewRound:             latest.Round + 1,
		Origin:                  domain.PublicationSuccessorHandBack,
		Reentry:                 &domain.PublicationSuccessorReentry{HeadSHA: head},
		ExternalFindingID:       trigger.ID,
		AdmittingProfileDigest:  profile.ProfileDigest,
	}
	return &handBackReentryPlan{item: open, successor: successor, projectID: run.ProjectID}, nil
}

func HandBackReentryDue(ctx context.Context, tx *store.ReadTx, runID domain.RunID, head string) (bool, error) {
	plan, err := planHandBackReentry(ctx, tx, runID, head)
	return plan != nil, err
}

func StartHandBackReentry(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID, head, base, observedLabel, eventID string, gate ProjectReadinessGate,
) (domain.ItemID, bool, error) {
	plan, err := planHandBackReentry(ctx, &tx.ReadTx, runID, head)
	if err != nil || plan == nil {
		return "", false, err
	}
	if err := requireProjectReady(ctx, gate, &tx.ReadTx, plan.projectID); err != nil {
		return "", false, fmt.Errorf("hand-back re-entry: %w", err)
	}
	plan.successor.Reentry.BaseSHA = base
	task := newReentryTask(plan.projectID, plan.successor)
	if err := task.validate(); err != nil {
		return "", false, fmt.Errorf("hand-back task: %w", err)
	}
	var superseded domain.ItemID
	if plan.item != nil {
		item := *plan.item
		item.ItemVersion++
		item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, time.Now().UTC(),
			"Superseded when the pull request was handed back for rework.", nil)
		if err != nil {
			return "", false, fmt.Errorf("withdraw ready item for hand-back: %w", err)
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return "", false, fmt.Errorf("withdraw ready item for hand-back: %w", err)
		}
		superseded = item.ID
	}
	if err := tx.RecordPublicationSuccessor(ctx, plan.successor); err != nil {
		return "", false, fmt.Errorf("record hand-back authority: %w", err)
	}
	if !plan.successor.InternalHandBack() {
		if err := tx.RecordExternalHandBackLabel(ctx, plan.successor.Key(), observedLabel, eventID); err != nil {
			return "", false, err
		}
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return "", false, err
	}
	entry, _, err := tx.EnqueueOutbox(ctx, plan.successor.TaskKey(), KindProductionPublicationRequested, payload)
	if err != nil {
		return "", false, err
	}
	if entry.Kind != KindProductionPublicationRequested || !bytes.Equal(entry.Payload, payload) {
		return "", false, fmt.Errorf("hand-back task disagrees with stored row: %w", domain.ErrImmutableTransition)
	}
	return superseded, true, nil
}
