package domain

import (
	"fmt"
	"slices"
)

type RunnerCapability string

const (
	CapDetachableWorkspace            RunnerCapability = "supports_detachable_workspace"
	CapPostExitExport                 RunnerCapability = "supports_post_exit_export"
	CapReadOnlyRemount                RunnerCapability = "supports_read_only_remount"
	CapCredentialVolumeDetach         RunnerCapability = "supports_credential_volume_detach"
	CapWorkspaceSnapshot              RunnerCapability = "supports_workspace_snapshot"
	CapNetworklessExport              RunnerCapability = "supports_networkless_export"
	CapEnforcedProviderEgress         RunnerCapability = "supports_enforced_provider_egress"
	CapCredentialFreeHostVerification RunnerCapability = "supports_credential_free_host_verification"

	CapCordonedSecretDenial                 RunnerCapability = "supports_cordoned_secret_denial"
	CapCordonedLaunchDenial                 RunnerCapability = "supports_cordoned_launch_denial"
	CapCordonedDaemonProtection             RunnerCapability = "supports_cordoned_daemon_protection"
	CapCordonedRunEndProof                  RunnerCapability = "supports_cordoned_run_end_proof"
	CapCordonedLaunchDenialOutsideSimulator RunnerCapability = "supports_cordoned_launch_denial_outside_simulator"
)

var AllRunnerCapabilities = []RunnerCapability{
	CapDetachableWorkspace,
	CapPostExitExport,
	CapReadOnlyRemount,
	CapCredentialVolumeDetach,
	CapWorkspaceSnapshot,
	CapNetworklessExport,
	CapEnforcedProviderEgress,
	CapCredentialFreeHostVerification,
	CapCordonedSecretDenial,
	CapCordonedLaunchDenial,
	CapCordonedDaemonProtection,
	CapCordonedRunEndProof,
	CapCordonedLaunchDenialOutsideSimulator,
}

func (c RunnerCapability) valid() bool {
	switch c {
	case CapDetachableWorkspace, CapPostExitExport, CapReadOnlyRemount,
		CapCredentialVolumeDetach, CapWorkspaceSnapshot, CapNetworklessExport,
		CapEnforcedProviderEgress, CapCredentialFreeHostVerification,
		CapCordonedSecretDenial, CapCordonedLaunchDenial,
		CapCordonedDaemonProtection, CapCordonedRunEndProof,
		CapCordonedLaunchDenialOutsideSimulator:
		return true
	default:
		return false
	}
}

type CapabilitySnapshot []RunnerCapability

func NewCapabilitySnapshot(caps ...RunnerCapability) CapabilitySnapshot {
	if len(caps) == 0 {
		return nil
	}
	out := slices.Clone(caps)
	slices.Sort(out)
	out = slices.Compact(out)
	return out
}

func (s CapabilitySnapshot) Validate() error {
	if s != nil && len(s) == 0 {
		return fmt.Errorf("capability snapshot: empty list must be nil: %w", ErrCapabilitiesNotCanonical)
	}
	for i, c := range s {
		if !c.valid() {
			return fmt.Errorf("capability %q: %w", c, ErrInvalidRunnerCapability)
		}
		if i == 0 {
			continue
		}
		switch {
		case c == s[i-1]:
			return fmt.Errorf("capability %q: %w", c, ErrDuplicate)
		case c < s[i-1]:
			return fmt.Errorf("capability %q after %q: %w", c, s[i-1], ErrCapabilitiesNotCanonical)
		}
	}
	return nil
}

func (s CapabilitySnapshot) Has(c RunnerCapability) bool { return slices.Contains(s, c) }

func (s CapabilitySnapshot) Clone() CapabilitySnapshot { return slices.Clone(s) }

func MissingCapabilities(declared CapabilitySnapshot, floor []RunnerCapability) []RunnerCapability {
	var missing []RunnerCapability
	for _, c := range floor {
		if !c.valid() || !declared.Has(c) {
			missing = append(missing, c)
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}
