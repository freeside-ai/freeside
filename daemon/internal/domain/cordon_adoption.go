package domain

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type CordonPin struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func (p CordonPin) Validate() error {
	if !filepath.IsAbs(p.Path) || filepath.Clean(p.Path) != p.Path {
		return errors.New("a pin needs a clean absolute path")
	}
	if !cordonSHA256.MatchString(p.SHA256) {
		return errors.New("a pin's SHA-256 must be 64 lowercase hex digits")
	}
	return nil
}

func (c CordonSettings) Pin(vendor AgentVendor) CordonPin {
	switch vendor {
	case AgentVendorClaude:
		return CordonPin{Path: c.AgentCLI, SHA256: c.AgentCLISHA256}
	case AgentVendorCodex:
		return CordonPin{Path: c.CodexCLI, SHA256: c.CodexCLISHA256}
	case AgentVendorAntigravity:
	}
	return CordonPin{}
}

func (c CordonSettings) WithPin(vendor AgentVendor, pin CordonPin) CordonSettings {
	switch vendor {
	case AgentVendorClaude:
		c.AgentCLI, c.AgentCLISHA256 = pin.Path, pin.SHA256
	case AgentVendorCodex:
		c.CodexCLI, c.CodexCLISHA256 = pin.Path, pin.SHA256
	case AgentVendorAntigravity:
	}
	return c
}

type CLIVersion struct {
	Major, Minor, Patch int
}

var cliVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func ParseCLIVersion(text string) (CLIVersion, error) {
	parts := cliVersion.FindStringSubmatch(text)
	if parts == nil {
		return CLIVersion{}, fmt.Errorf("%q is not a final three-part release", text)
	}
	var v CLIVersion
	for i, part := range []*int{&v.Major, &v.Minor, &v.Patch} {
		n, err := strconv.Atoi(parts[i+1])
		if err != nil {
			return CLIVersion{}, err
		}
		*part = n
	}
	return v, nil
}

func (v CLIVersion) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

func (v CLIVersion) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

func (v *CLIVersion) UnmarshalText(text []byte) error {
	parsed, err := ParseCLIVersion(string(text))
	if err == nil {
		*v = parsed
	}
	return err
}

func (v CLIVersion) Compare(other CLIVersion) int {
	return cmp.Or(cmp.Compare(v.Major, other.Major), cmp.Compare(v.Minor, other.Minor), cmp.Compare(v.Patch, other.Patch))
}

type CordonAdoptionState string

const (
	CordonAdoptionProving    CordonAdoptionState = "proving"
	CordonAdoptionDraining   CordonAdoptionState = "draining"
	CordonAdoptionCommitted  CordonAdoptionState = "committed"
	CordonAdoptionRestoring  CordonAdoptionState = "restoring"
	CordonAdoptionServing    CordonAdoptionState = "serving"
	CordonAdoptionRestored   CordonAdoptionState = "restored"
	CordonAdoptionRejected   CordonAdoptionState = "rejected"
	CordonAdoptionDeferred   CordonAdoptionState = "deferred"
	CordonAdoptionCanceled   CordonAdoptionState = "canceled"
	CordonAdoptionSuperseded CordonAdoptionState = "superseded"
	CordonAdoptionUnserved   CordonAdoptionState = "unserved"
)

var AllCordonAdoptionStates = []CordonAdoptionState{
	CordonAdoptionProving, CordonAdoptionDraining, CordonAdoptionCommitted, CordonAdoptionRestoring,
	CordonAdoptionServing, CordonAdoptionRestored, CordonAdoptionRejected, CordonAdoptionDeferred,
	CordonAdoptionCanceled, CordonAdoptionSuperseded, CordonAdoptionUnserved,
}

func (s CordonAdoptionState) valid() bool {
	switch s {
	case CordonAdoptionProving, CordonAdoptionDraining, CordonAdoptionCommitted, CordonAdoptionRestoring,
		CordonAdoptionServing, CordonAdoptionRestored, CordonAdoptionRejected, CordonAdoptionDeferred,
		CordonAdoptionCanceled, CordonAdoptionSuperseded, CordonAdoptionUnserved:
		return true
	default:
		return false
	}
}

func (s CordonAdoptionState) Active() bool {
	return s == CordonAdoptionProving || s.HoldsNewWork()
}

func (s CordonAdoptionState) HoldsNewWork() bool {
	return s == CordonAdoptionDraining || s.Saved()
}

func (s CordonAdoptionState) Saved() bool {
	return s == CordonAdoptionCommitted || s == CordonAdoptionRestoring
}

func (s CordonAdoptionState) mayBecome(next CordonAdoptionState) bool {
	var allowed []CordonAdoptionState
	switch s {
	case CordonAdoptionProving:
		allowed = []CordonAdoptionState{
			CordonAdoptionDraining, CordonAdoptionRejected, CordonAdoptionDeferred,
			CordonAdoptionCanceled, CordonAdoptionSuperseded,
		}
	case CordonAdoptionDraining:
		allowed = []CordonAdoptionState{
			CordonAdoptionCommitted, CordonAdoptionRejected, CordonAdoptionDeferred,
			CordonAdoptionCanceled, CordonAdoptionSuperseded,
		}
	case CordonAdoptionCommitted:
		allowed = []CordonAdoptionState{
			CordonAdoptionServing, CordonAdoptionRestoring, CordonAdoptionSuperseded, CordonAdoptionUnserved,
		}
	case CordonAdoptionRestoring:
		allowed = []CordonAdoptionState{CordonAdoptionRestored, CordonAdoptionSuperseded, CordonAdoptionUnserved}
	case CordonAdoptionDeferred, CordonAdoptionCanceled, CordonAdoptionSuperseded:
		allowed = []CordonAdoptionState{CordonAdoptionProving}
	case CordonAdoptionRejected, CordonAdoptionServing, CordonAdoptionRestored, CordonAdoptionUnserved:
	}
	return slices.Contains(allowed, next)
}

type CordonAdoptionReason string

const (
	CordonAdoptionSignatureRefused   CordonAdoptionReason = "signature_refused"
	CordonAdoptionVersionUnreadable  CordonAdoptionReason = "version_unreadable"
	CordonAdoptionPrerelease         CordonAdoptionReason = "prerelease"
	CordonAdoptionNotNewer           CordonAdoptionReason = "not_newer"
	CordonAdoptionMovedOff           CordonAdoptionReason = "moved_off"
	CordonAdoptionBaselineUnknown    CordonAdoptionReason = "baseline_unknown"
	CordonAdoptionContractFailed     CordonAdoptionReason = "cli_contract_failed"
	CordonAdoptionConformanceFailed  CordonAdoptionReason = "conformance_failed"
	CordonAdoptionLaunchProofFailed  CordonAdoptionReason = "launch_proof_failed"
	CordonAdoptionProofUnavailable   CordonAdoptionReason = "proof_unavailable"
	CordonAdoptionProofExpired       CordonAdoptionReason = "proof_expired"
	CordonAdoptionBuildChanged       CordonAdoptionReason = "build_changed"
	CordonAdoptionOtherControl       CordonAdoptionReason = "other_control"
	CordonAdoptionInterrupted        CordonAdoptionReason = "interrupted"
	CordonAdoptionRevoked            CordonAdoptionReason = "revoked"
	CordonAdoptionSettingsChanged    CordonAdoptionReason = "settings_changed"
	CordonAdoptionServingUnproved    CordonAdoptionReason = "serving_unproved"
	CordonAdoptionFallbackUnproved   CordonAdoptionReason = "fallback_unproved"
	CordonAdoptionFallbackNotAllowed CordonAdoptionReason = "fallback_not_authorized"
	CordonAdoptionFallbackMissing    CordonAdoptionReason = "fallback_missing"
)

var AllCordonAdoptionReasons = []CordonAdoptionReason{
	CordonAdoptionSignatureRefused, CordonAdoptionVersionUnreadable, CordonAdoptionPrerelease,
	CordonAdoptionNotNewer, CordonAdoptionMovedOff, CordonAdoptionBaselineUnknown, CordonAdoptionContractFailed,
	CordonAdoptionConformanceFailed, CordonAdoptionLaunchProofFailed, CordonAdoptionProofUnavailable,
	CordonAdoptionProofExpired, CordonAdoptionBuildChanged, CordonAdoptionOtherControl,
	CordonAdoptionInterrupted, CordonAdoptionRevoked, CordonAdoptionSettingsChanged,
	CordonAdoptionServingUnproved, CordonAdoptionFallbackUnproved, CordonAdoptionFallbackNotAllowed,
	CordonAdoptionFallbackMissing,
}

func (r CordonAdoptionReason) valid() bool {
	switch r {
	case CordonAdoptionSignatureRefused, CordonAdoptionVersionUnreadable, CordonAdoptionPrerelease,
		CordonAdoptionNotNewer, CordonAdoptionMovedOff, CordonAdoptionBaselineUnknown, CordonAdoptionContractFailed,
		CordonAdoptionConformanceFailed, CordonAdoptionLaunchProofFailed, CordonAdoptionProofUnavailable,
		CordonAdoptionProofExpired, CordonAdoptionBuildChanged, CordonAdoptionOtherControl,
		CordonAdoptionInterrupted, CordonAdoptionRevoked, CordonAdoptionSettingsChanged,
		CordonAdoptionServingUnproved, CordonAdoptionFallbackUnproved, CordonAdoptionFallbackNotAllowed,
		CordonAdoptionFallbackMissing:
		return true
	default:
		return false
	}
}

func (r CordonAdoptionReason) ProofFailure() bool {
	return r == CordonAdoptionContractFailed || r == CordonAdoptionConformanceFailed ||
		r == CordonAdoptionLaunchProofFailed
}

type CordonAdoptionCandidate struct {
	Vendor         AgentVendor `json:"vendor"`
	Prior          CordonPin   `json:"prior"`
	ProposedPath   string      `json:"proposed_path"`
	ProposedSHA256 string      `json:"proposed_sha256,omitempty"`
	PolicyRevision int         `json:"policy_revision"`
	SourceRevision int         `json:"source_revision"`
	DaemonBuild    Digest      `json:"daemon_build"`
}

func (c CordonAdoptionCandidate) Proposed() CordonPin {
	return CordonPin{Path: c.ProposedPath, SHA256: c.ProposedSHA256}
}

func (c CordonAdoptionCandidate) validate() error {
	if c.Vendor != AgentVendorClaude && c.Vendor != AgentVendorCodex {
		return fmt.Errorf("vendor %q: %w", c.Vendor, ErrInvalidAgentVendor)
	}
	if err := c.Prior.Validate(); err != nil {
		return fmt.Errorf("prior: %w", err)
	}
	if !filepath.IsAbs(c.ProposedPath) || filepath.Clean(c.ProposedPath) != c.ProposedPath {
		return errors.New("the proposed build needs a clean absolute path")
	}
	if c.ProposedSHA256 != "" && !cordonSHA256.MatchString(c.ProposedSHA256) {
		return errors.New("the proposed build's SHA-256 must be 64 lowercase hex digits")
	}
	if c.PolicyRevision < 1 || c.SourceRevision < c.PolicyRevision {
		return fmt.Errorf("policy revision %d and source revision %d: %w", c.PolicyRevision, c.SourceRevision, ErrNonPositive)
	}
	if !contentaddr.Valid(string(c.DaemonBuild)) {
		return fmt.Errorf("daemon build %q: %w", c.DaemonBuild, ErrInvalidDigest)
	}
	return nil
}

type CordonAdoption struct {
	CordonAdoptionCandidate
	ID                  int64                `json:"id"`
	State               CordonAdoptionState  `json:"state"`
	Reason              CordonAdoptionReason `json:"reason,omitempty"`
	Detail              string               `json:"detail,omitempty"`
	PriorVersion        *CLIVersion          `json:"prior_version,omitempty"`
	ProposedVersion     *CLIVersion          `json:"proposed_version,omitempty"`
	ConfigurationDigest Digest               `json:"configuration_digest,omitempty"`
	ProvedAt            *time.Time           `json:"proved_at,omitempty"`
	ActivatedRevision   int                  `json:"activated_revision,omitempty"`
	RestoredRevision    int                  `json:"restored_revision,omitempty"`
	Tries               int                  `json:"tries"`
	ProofFailures       int                  `json:"proof_failures"`
	RetryAt             *time.Time           `json:"retry_at,omitempty"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
}

var ErrCordonAdoptionTransition = errors.New("the adoption can't move there from its state")

func NewCordonAdoption(candidate CordonAdoptionCandidate, at time.Time) (CordonAdoption, error) {
	a := CordonAdoption{
		CordonAdoptionCandidate: candidate, State: CordonAdoptionProving, Tries: 1,
		CreatedAt: at.UTC(), UpdatedAt: at.UTC(),
	}
	return a, a.Validate()
}

func RejectedCordonAdoption(
	candidate CordonAdoptionCandidate, reason CordonAdoptionReason, detail string, at time.Time,
) (CordonAdoption, error) {
	a := CordonAdoption{
		CordonAdoptionCandidate: candidate, State: CordonAdoptionRejected, Reason: reason, Detail: detail, Tries: 1,
		CreatedAt: at.UTC(), UpdatedAt: at.UTC(),
	}
	return a, a.Validate()
}

func (a CordonAdoption) Move(next CordonAdoptionState, reason CordonAdoptionReason, detail string, at time.Time) (CordonAdoption, error) {
	if !a.State.mayBecome(next) {
		return CordonAdoption{}, fmt.Errorf("%w: %s to %s", ErrCordonAdoptionTransition, a.State, next)
	}
	a.State, a.Reason, a.Detail, a.RetryAt, a.UpdatedAt = next, reason, detail, nil, at.UTC()
	if reason.ProofFailure() {
		a.ProofFailures++
	}
	return a, nil
}

func (a CordonAdoption) Retry(candidate CordonAdoptionCandidate, at time.Time) (CordonAdoption, error) {
	next, err := a.Move(CordonAdoptionProving, "", "", at)
	if err != nil {
		return CordonAdoption{}, err
	}
	next.CordonAdoptionCandidate = candidate
	next.Tries++
	next.PriorVersion, next.ProposedVersion, next.ConfigurationDigest, next.ProvedAt = nil, nil, "", nil
	return next, nil
}

func (a CordonAdoption) Validate() error {
	if err := a.validate(); err != nil {
		return fmt.Errorf("cordon adoption: %w", err)
	}
	if !a.State.valid() {
		return fmt.Errorf("cordon adoption state %q is unknown", a.State)
	}
	if a.Reason != "" && !a.Reason.valid() {
		return fmt.Errorf("cordon adoption reason %q is unknown", a.Reason)
	}
	ended := !a.State.Active() && a.State != CordonAdoptionServing
	if (ended || a.State == CordonAdoptionRestoring) && a.Reason == "" {
		return fmt.Errorf("cordon adoption %s needs a reason", a.State)
	}
	if a.State != CordonAdoptionRejected && a.ProposedSHA256 == "" {
		return fmt.Errorf("cordon adoption %s needs the proposed build's SHA-256", a.State)
	}
	if a.State.HoldsNewWork() || a.State == CordonAdoptionServing {
		if a.PriorVersion == nil || a.ProposedVersion == nil || a.ProvedAt == nil ||
			!contentaddr.Valid(string(a.ConfigurationDigest)) {
			return fmt.Errorf("cordon adoption %s needs both versions and its proof", a.State)
		}
		if a.ProposedVersion.Compare(*a.PriorVersion) <= 0 {
			return fmt.Errorf("cordon adoption %s needs a newer version", a.State)
		}
	}
	if (a.State.Saved() || a.State == CordonAdoptionServing) && a.ActivatedRevision < 1 {
		return fmt.Errorf("cordon adoption %s needs its settings revision", a.State)
	}
	if a.State == CordonAdoptionRestoring && a.RestoredRevision <= a.ActivatedRevision {
		return errors.New("cordon adoption restoring needs its restored settings revision")
	}
	if a.Tries < 1 || a.ProofFailures < 0 || a.ProofFailures > a.Tries {
		return fmt.Errorf("cordon adoption counts %d tries and %d failures: %w", a.Tries, a.ProofFailures, ErrNonPositive)
	}
	if a.CreatedAt.IsZero() || a.UpdatedAt.Before(a.CreatedAt) {
		return fmt.Errorf("cordon adoption: %w", ErrMissingTimestamp)
	}
	return nil
}

type CordonAdoptionPolicy struct {
	Revision         int           `json:"revision"`
	SetBy            string        `json:"set_by"`
	SetAt            time.Time     `json:"set_at"`
	Vendors          []AgentVendor `json:"vendors"`
	SettingsRevision int           `json:"settings_revision"`

	Settings CordonSettings `json:"-"`

	pinned map[string]bool
}

func (p CordonAdoptionPolicy) MovedOff(vendor AgentVendor, sha256 string) bool {
	return p.pinned[sha256] && p.Settings.Pin(vendor).SHA256 != sha256
}

func (p CordonAdoptionPolicy) Allows(vendor AgentVendor) bool {
	return slices.Contains(p.Vendors, vendor) && slices.Contains(p.Settings.AdoptVendorUpdates, vendor)
}

func ResolveCordonAdoptionPolicy(
	revisions []InstanceSettingsRevision, adopted map[int]bool,
) (policy CordonAdoptionPolicy, found bool, err error) {
	pinned := map[string]bool{}
	for _, revision := range revisions {
		if revision.Section != InstanceSectionExecutionPause {
			policy.SettingsRevision = revision.Revision
		}
		if revision.Section != InstanceSectionCordon {
			continue
		}
		if revision.Cleared() {
			policy, found = CordonAdoptionPolicy{SettingsRevision: revision.Revision}, false
			continue
		}
		settings, _, err := DecodeInstanceSection(revision.Section, revision.Value)
		if err != nil {
			return CordonAdoptionPolicy{}, false, err
		}
		policy.Settings, found = *settings.Cordon, true
		for _, vendor := range AllAgentVendors {
			pinned[settings.Cordon.Pin(vendor).SHA256] = true
		}
		if !adopted[revision.Revision] {
			policy.Revision, policy.SetBy, policy.SetAt = revision.Revision, revision.SetBy, revision.SetAt
			policy.Vendors = slices.Clone(settings.Cordon.AdoptVendorUpdates)
		}
	}
	policy.pinned = pinned
	return policy, found && policy.Revision > 0, nil
}
