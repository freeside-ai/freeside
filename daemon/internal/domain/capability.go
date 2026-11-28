package domain

import (
	"fmt"
	"slices"
)

// RunnerCapability is an isolation property a runner backend either has or
// lacks (plan §5.7). Backends declare capabilities, policy states minimums,
// and an unmet minimum is a typed refusal, never a silent downgrade: a weaker
// isolation class is a different risk posture, not a degraded mode.
//
// The vocabulary lives here rather than in exec because an admitted
// declaration is persisted (see CapabilitySnapshot and ExecutionAdmission) and
// re-gated at reconstruction, and neither domain nor store may import exec.
// exec aliases this type, so there is still exactly one registration point.
type RunnerCapability string

// The named §5.7 capabilities.
const (
	CapDetachableWorkspace    RunnerCapability = "supports_detachable_workspace"
	CapPostExitExport         RunnerCapability = "supports_post_exit_export"
	CapReadOnlyRemount        RunnerCapability = "supports_read_only_remount"
	CapCredentialVolumeDetach RunnerCapability = "supports_credential_volume_detach"
	CapWorkspaceSnapshot      RunnerCapability = "supports_workspace_snapshot"
	CapNetworklessExport      RunnerCapability = "supports_networkless_export"
	// CapEnforcedProviderEgress is the proven writer-egress boundary (§5.7,
	// issue #327): the agent workspace reaches only the declared provider
	// authorities through the daemon's CONNECT proxy on a host-only network,
	// with DNS and direct connections refuted by live probes. It attests the
	// enforcement #302 built, distinct from the *requested* EgressProfile.
	CapEnforcedProviderEgress RunnerCapability = "supports_enforced_provider_egress"
	// CapCredentialFreeHostVerification is the macOS verification executor's
	// own declaration (§5.7, macOS Execution): a host-side room that holds no
	// provider or GitHub credential and no placeholder, runs no agent, and
	// confines each job's network, writes, dependencies, and slot home. The
	// executor's full conformance pass (#2879) earns it, and it is the one
	// capability that lets a host-side class run under unattended.
	CapCredentialFreeHostVerification RunnerCapability = "supports_credential_free_host_verification"

	// The cordoned class's capabilities (§5.7, Cordoned Runs). Each of the
	// first three proves one of the cordon's fixed denials and the last
	// proves how a run ends. Only cordoned_host_process can earn them, and
	// it can earn nothing else (ProvableCapabilities).

	// CapCordonedSecretDenial proves a run can't read the owner's
	// credentials or the login keychain, and can't read or write any
	// instance's daemon state or the enrolled tokens.
	CapCordonedSecretDenial RunnerCapability = "supports_cordoned_secret_denial"
	// CapCordonedLaunchDenial proves a run can't start anything outside the
	// cordon: through launchd or Launch Services, as a launchd job that
	// loads later, or in a Simulator device.
	CapCordonedLaunchDenial RunnerCapability = "supports_cordoned_launch_denial"
	// CapCordonedDaemonProtection proves a run can't signal or attach to a
	// process outside the run, and can't write anything the daemon, import,
	// clean verification, or publication trusts.
	CapCordonedDaemonProtection RunnerCapability = "supports_cordoned_daemon_protection"
	// CapCordonedRunEndProof proves the daemon finds every process a run
	// started, ends any still alive, and shows that none remains before
	// export.
	CapCordonedRunEndProof RunnerCapability = "supports_cordoned_run_end_proof"
	// CapCordonedLaunchDenialOutsideSimulator proves a run can't start
	// anything outside the cordon through launchd or Launch Services or as a
	// launchd job that loads later. It says nothing about a Simulator
	// device: it is the launch denial left once the Simulator setting lifts
	// that part, so only the two Simulator classes can earn it.
	CapCordonedLaunchDenialOutsideSimulator RunnerCapability = "supports_cordoned_launch_denial_outside_simulator"
)

// AllRunnerCapabilities lists every valid RunnerCapability; it drives
// table-driven tests and is the single place a new capability is registered.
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

// CapabilitySnapshot is the persisted form of a spawn-time capability
// declaration: a canonical (sorted, deduplicated) slice, not the runtime map
// exec declares them in. One admission therefore has exactly one byte form,
// which is what a content-addressed identity and write-once replay
// convergence both depend on.
type CapabilitySnapshot []RunnerCapability

// NewCapabilitySnapshot returns the canonical snapshot of the given
// capabilities: sorted, deduplicated, and detached from the caller's backing
// array. An empty input collapses to nil, so "declared nothing" has one
// representation. It does not reject unknown members; Validate does, at the
// boundary where an admission is built or decoded.
func NewCapabilitySnapshot(caps ...RunnerCapability) CapabilitySnapshot {
	if len(caps) == 0 {
		return nil
	}
	out := slices.Clone(caps)
	slices.Sort(out)
	out = slices.Compact(out)
	return out
}

// Validate reports whether the snapshot is canonical and every member
// registered. A decoded snapshot that is unsorted or carries a duplicate is
// rejected rather than normalized: two byte-forms for one declaration would
// give one admission two identities.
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

// Has reports whether the snapshot declares c.
func (s CapabilitySnapshot) Has(c RunnerCapability) bool { return slices.Contains(s, c) }

// Clone returns an independent copy; nil clones to nil.
func (s CapabilitySnapshot) Clone() CapabilitySnapshot { return slices.Clone(s) }

// MissingCapabilities returns the floor members a declaration does not cover,
// sorted and deduplicated for deterministic rendering, or nil when the
// declaration satisfies the floor. An invalid capability name in the floor
// counts as missing, so a policy typo can never widen into an accidental pass.
//
// It is the shared predicate behind both admission (exec.CheckCapabilities,
// which gates a spawn against the live declaration) and re-admission (the
// store's reconstruction gate, which re-checks a persisted snapshot against
// the floor current policy states). One implementation means the two cannot
// disagree about what "satisfies the floor" means.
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
