package signet

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrHostLossStale = errors.New("the host loss this item offers no longer matches the host")

func (s *Service) applyDeclareHostLost(
	ctx context.Context, tx *store.WriteTx,
	command domain.Command, item domain.AttentionItem, status domain.ItemStatus,
) error {
	binding := item.HostLossBinding
	if binding == nil {
		return fmt.Errorf("item %q carries no host loss binding: %w", item.ID, ErrHostLossStale)
	}
	host, err := tx.ExecutionHost(ctx, binding.HostID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("host %q isn't registered: %w", binding.HostID, ErrHostLossStale)
	}
	if err != nil {
		return err
	}
	outOfReach := host.Carries(domain.ExecutionHostUnreachable) || host.Carries(domain.ExecutionHostOtherBuild)
	if !outOfReach || host.Carries(domain.ExecutionHostLost) {
		return fmt.Errorf("host %q isn't unreachable or on another build, and undeclared: %w", binding.HostID, ErrHostLossStale)
	}
	held, err := tx.ExecutionHostLaunches(ctx, binding.HostID)
	if err != nil {
		return err
	}
	if !binding.Equal(domain.NewHostLossBinding(binding.HostID, held)) {
		return fmt.Errorf("host %q holds other launches: %w", binding.HostID, ErrHostLossStale)
	}
	now := s.now().UTC()
	if _, err := tx.SetExecutionHostCondition(ctx, binding.HostID, domain.ExecutionHostLost, now); err != nil {
		return err
	}
	return concludeItem(ctx, tx, command, item, status, now)
}
