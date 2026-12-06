package signet

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (s *Service) applyReviewRecovery(
	ctx context.Context, tx *store.WriteTx,
	command domain.Command, item domain.AttentionItem, status domain.ItemStatus,
) error {
	if item.ReviewRecoveryBinding == nil {
		return domain.ErrReviewRecoveryBindingMissing
	}
	now := s.now().UTC()
	if err := concludeItem(ctx, tx, command, item, status, now); err != nil {
		return err
	}
	binding := *item.ReviewRecoveryBinding
	commandID := command.CommandID
	return tx.RecordReviewRecoveryTransition(ctx, domain.ReviewRecoveryTransition{
		RunID: binding.RunID, InvocationID: binding.InvocationID, Round: binding.Round,
		BaseSHA: binding.BaseSHA, HeadSHA: binding.HeadSHA,
		FailureDigest: binding.FailureDigest, CommandID: &commandID,
		Reason: fmt.Sprintf("recover_review accepted on item %s from device %s",
			item.ID, command.DeviceID),
		OccurredAt: now,
	})
}
