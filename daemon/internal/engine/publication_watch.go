package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	DefaultPRChecksDeadline    = 30 * time.Minute
	DefaultReviewWaitThreshold = 24 * time.Hour
)

func PublicationWatchDeadline(kind domain.ScheduleKind) (time.Duration, bool) {
	switch kind {
	case domain.SchedulePRChecksDeadline:
		return DefaultPRChecksDeadline, true
	case domain.ScheduleReviewWaitThreshold:
		return DefaultReviewWaitThreshold, true
	case domain.ScheduleInstallationPoll, domain.ScheduleDoctor, domain.ScheduleJanitor, domain.ScheduleImageUpkeep, domain.ScheduleAgentBaseBump:
	}
	return 0, false
}

func PublicationWatchScheduleID(kind domain.ScheduleKind, itemID domain.ItemID) domain.ScheduleID {
	return domain.ScheduleID(fmt.Sprintf("schedule-%s-%s", kind, itemID))
}

func armPublicationWatches(
	ctx context.Context,
	st *store.Store,
	item domain.AttentionItem,
	now time.Time,
) error {
	now = now.UTC()
	return st.Write(ctx, func(tx *store.WriteTx) error {
		current, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return fmt.Errorf("arm publication watches item %s: %w", item.ID, err)
		}
		if current.Status != domain.StatusOpen {
			return nil
		}
		if current.Subject.Type != domain.SubjectRun || current.Subject.RunID == nil ||
			current.Subject.ID != domain.SubjectID(*current.Subject.RunID) {
			return fmt.Errorf("arm publication watches item %s has no exact run binding",
				current.ID)
		}
		run, err := tx.GetRun(ctx, *current.Subject.RunID)
		if err != nil {
			return fmt.Errorf("arm publication watches run %s: %w", *current.Subject.RunID, err)
		}
		policy, err := tx.GetResolvedPolicy(ctx, run.ID)
		if err != nil {
			return fmt.Errorf("arm publication watches policy %s: %w", run.ID, err)
		}
		if run.ProjectID != current.ProjectID || policy.RunID != run.ID ||
			policy.Digest != run.PolicyDigest {
			return fmt.Errorf("arm publication watches item %s authority mismatch",
				current.ID)
		}
		itemID, version := current.ID, current.ItemVersion
		runID, policyDigest := run.ID, policy.Digest
		subject := domain.ScheduleSubject{
			Type:   domain.ScheduleSubjectAttentionItem,
			ItemID: &itemID, ItemVersion: &version,
		}
		checksFireAt := now.Add(DefaultPRChecksDeadline)
		reviewFireAt := now.Add(DefaultReviewWaitThreshold)
		inputs := []domain.ScheduleInput{
			{
				ID:        PublicationWatchScheduleID(domain.SchedulePRChecksDeadline, current.ID),
				ProjectID: current.ProjectID, Kind: domain.SchedulePRChecksDeadline,
				Subject: subject, RunID: &runID, PolicyDigest: &policyDigest,
				CreatedAt: now, FireAt: &checksFireAt,
			},
			{
				ID:        PublicationWatchScheduleID(domain.ScheduleReviewWaitThreshold, current.ID),
				ProjectID: current.ProjectID, Kind: domain.ScheduleReviewWaitThreshold,
				Subject: subject, RunID: &runID, PolicyDigest: &policyDigest,
				CreatedAt: now, FireAt: &reviewFireAt,
			},
		}
		for _, in := range inputs {
			_, err := tx.GetSchedule(ctx, in.ID)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				return fmt.Errorf("arm publication watch %s: %w", in.ID, err)
			default:
				continue
			}
			desired, err := domain.NewSchedule(in)
			if err != nil {
				return fmt.Errorf("arm publication watch %s: %w", in.ID, err)
			}
			if err := scheduler.Converge(ctx, tx, desired, now); err != nil {
				return fmt.Errorf("arm publication watch %s: %w", in.ID, err)
			}
		}
		return nil
	})
}
