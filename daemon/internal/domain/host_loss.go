package domain

import (
	"cmp"
	"fmt"
	"slices"
)

type HostLossBinding struct {
	HostID   ExecutionHostID  `json:"host_id"`
	Launches []HostLossLaunch `json:"launches"`
}

type HostLossLaunch struct {
	InvocationID   InvocationID    `json:"invocation_id"`
	AuthIdentityID *AuthIdentityID `json:"auth_identity_id"`
}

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
