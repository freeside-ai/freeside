package signet

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// ErrHostLossStale refuses a declare_host_lost whose item no longer
// describes the host: it answers again on the daemon's build, is already
// lost or gone, or holds launches the item doesn't name. The refused command changes nothing, and
// the notice is rewritten or resolved by the daemon's next host pass.
var ErrHostLossStale = errors.New("the host loss this item offers no longer matches the host")

// applyDeclareHostLost records the operator's word that an execution host is
// lost (plan §5.7, Host states): it sets the host's lost condition and
// concludes the item, which keeps its binding as the record of the
// enrollments the host had. Setting lost ends attempts nobody can ask the
// host about, so this is a Tier A gate, and the accepting write trusts no
// part of the stored offer. It re-checks, against the store it writes:
//
//   - the item carries a binding;
//   - the host exists, carries unreachable or other_build, and doesn't carry
//     lost. Either state means the daemon can't ask the host about its
//     launches, and which of the two the item was raised for decides nothing;
//   - the launches the host holds, and the enrollment of each, are exactly
//     those the binding names, so the operator decided about every one.
//
// The attempts end afterward, when the driver next reads each one on a lost
// host, so a restart between the two loses nothing.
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
