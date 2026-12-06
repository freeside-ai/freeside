package signet

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (s *Service) applyReviewConfigurationRecovery(
	ctx context.Context, tx *store.WriteTx,
	command domain.Command, item domain.AttentionItem, status domain.ItemStatus,
) error {
	if item.ReviewConfigurationRecovery == nil {
		return domain.ErrReviewConfigRecoveryBindingMissing
	}
	now := s.now().UTC()
	if err := concludeItem(ctx, tx, command, item, status, now); err != nil {
		return err
	}
	binding := *item.ReviewConfigurationRecovery
	superseding, err := tx.LatestTrustProfile(ctx, binding.Repo)
	if err != nil {
		return fmt.Errorf("resolve adoption target for %q: %w", binding.Repo, err)
	}
	if s.effectiveReviewConfig != nil {
		if effective := s.effectiveReviewConfig(); effective != "" &&
			(superseding.Review.Mode != domain.ReviewFreesideInvoked ||
				superseding.Review.ConfigDigest != effective) {
			return fmt.Errorf("adoption target %s: %w",
				superseding.ProfileDigest, domain.ErrReviewConfigAdoptionIneffective)
		}
	}
	commandID := command.CommandID
	return tx.RecordReviewConfigurationRecoveryTransition(ctx, domain.ReviewConfigurationRecoveryTransition{
		RunID: binding.RunID, InvocationID: binding.InvocationID, Round: binding.Round,
		BaseSHA: binding.BaseSHA, HeadSHA: binding.HeadSHA,
		FailureDigest: binding.FailureDigest,
		Repo:          binding.Repo, RepositoryID: binding.RepositoryID,
		SupersededProfileDigest:  binding.SupersededProfileDigest,
		SupersedingProfileDigest: superseding.ProfileDigest,
		CommandID:                &commandID,
		Reason: fmt.Sprintf("adopt_review_configuration accepted on item %s from device %s",
			item.ID, command.DeviceID),
		OccurredAt: now,
	})
}
