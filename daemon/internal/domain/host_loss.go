package domain

import (
	"cmp"
	"fmt"
	"slices"
)

// HostLossBinding is what declaring an execution host lost covers, on the
// unreachable or other-build notice that offers the declaration (plan §5.7,
// Host states): every launch the host held when the notice was last written, and the
// enrollment each holds a lease on. The accepting write compares it with
// what the host holds then. On the concluded notice it stays as the record
// of whose sign-ins the lost host had.
type HostLossBinding struct {
	HostID ExecutionHostID `json:"host_id"`
	// Launches is sorted by invocation and never empty: a host that holds
	// nothing has nothing to declare lost.
	Launches []HostLossLaunch `json:"launches"`
}

// HostLossLaunch is one launch a HostLossBinding covers. AuthIdentityID is
// null for a launch admitted with no enrollment.
type HostLossLaunch struct {
	InvocationID   InvocationID    `json:"invocation_id"`
	AuthIdentityID *AuthIdentityID `json:"auth_identity_id"`
}

// NewHostLossBinding is the binding for the launches host holds, and nil
// when it holds none.
func NewHostLossBinding(host ExecutionHostID, held []ExecutionAdmission) *HostLossBinding {
	if len(held) == 0 {
		return nil
	}
	binding := &HostLossBinding{HostID: host, Launches: make([]HostLossLaunch, len(held))}
	for i, launch := range held {
		binding.Launches[i] = HostLossLaunch{
			InvocationID: launch.InvocationID, AuthIdentityID: clonePtr(launch.AuthIdentityID),
		}
	}
	slices.SortFunc(binding.Launches, compareHostLossLaunches)
	return binding
}

func compareHostLossLaunches(a, b HostLossLaunch) int {
	return cmp.Compare(a.InvocationID, b.InvocationID)
}

// Validate checks the binding's shape. Whether it still describes the host
// is the accepting write's question.
func (b HostLossBinding) Validate() error {
	switch b.HostID {
	case "":
		return fmt.Errorf("host loss binding host_id: %w", ErrEmptyID)
	case DaemonHostID:
		return fmt.Errorf("host loss binding names the daemon's host: %w", ErrHostLossBindingInvalid)
	}
	if len(b.Launches) == 0 {
		return fmt.Errorf("host loss binding names no launch: %w", ErrHostLossBindingInvalid)
	}
	for i, launch := range b.Launches {
		if launch.InvocationID == "" || launch.AuthIdentityID != nil && *launch.AuthIdentityID == "" {
			return fmt.Errorf("host loss binding launch %d: %w", i, ErrEmptyID)
		}
		if i > 0 && compareHostLossLaunches(b.Launches[i-1], launch) >= 0 {
			return fmt.Errorf("host loss binding launches aren't sorted and unique: %w", ErrHostLossBindingInvalid)
		}
	}
	return nil
}

// Equal reports whether two bindings cover the same launches of the same
// host under the same enrollments.
func (b *HostLossBinding) Equal(other *HostLossBinding) bool {
	if b == nil || other == nil {
		return b == other
	}
	return b.HostID == other.HostID && slices.EqualFunc(b.Launches, other.Launches,
		func(x, y HostLossLaunch) bool {
			return x.InvocationID == y.InvocationID && ptrEqual(x.AuthIdentityID, y.AuthIdentityID)
		})
}

func (b *HostLossBinding) clone() *HostLossBinding {
	if b == nil {
		return nil
	}
	out := HostLossBinding{HostID: b.HostID, Launches: slices.Clone(b.Launches)}
	for i := range out.Launches {
		out.Launches[i].AuthIdentityID = clonePtr(out.Launches[i].AuthIdentityID)
	}
	return &out
}

// validateHostLoss holds the declaration to what it covers: the action and
// the binding come together, only on a system_health item. Offering the
// action on another type is the allowed-action policy's to refuse.
func (i AttentionItem) validateHostLoss() error {
	if i.HostLossBinding == nil {
		if i.Type == AttentionSystemHealth && i.Offers(ActionDeclareHostLost) {
			return fmt.Errorf("item %s offers declare_host_lost without a binding: %w",
				i.ID, ErrHostLossBindingMissing)
		}
		return nil
	}
	if i.Type != AttentionSystemHealth {
		return fmt.Errorf("item %s type %q carries a host loss binding: %w",
			i.ID, i.Type, ErrHostLossBindingOutsideItem)
	}
	if !i.Offers(ActionDeclareHostLost) {
		return fmt.Errorf("item %s carries a host loss binding without declare_host_lost: %w",
			i.ID, ErrHostLossBindingInvalid)
	}
	return i.HostLossBinding.Validate()
}
