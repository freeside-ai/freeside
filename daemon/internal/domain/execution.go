package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

// admissionEncodingVersion tags the canonical serialization
// ExecutionAdmission.ComputeID digests. A change to the encoding is a change
// to every admission's identity, so it is versioned explicitly rather than
// left implicit in the struct's field order.
const (
	admissionEncodingVersion                   = "freeside.execution.admission/v1"
	admissionInputEncodingVersion              = "freeside.execution.admission/v2"
	admissionBackendConfigEncodingVersion      = "freeside.execution.admission/v3"
	admissionAgentEncodingVersion              = "freeside.execution.admission/v4"
	admissionCapabilityManifestEncodingVersion = "freeside.execution.admission/v5"
	admissionHydrationEncodingVersion          = "freeside.execution.admission/v6"
	admissionSettingsEncodingVersion           = "freeside.execution.admission/v7"
	admissionRecipeBindingEncodingVersion      = "freeside.execution.admission/v8"
	admissionExecutionHostEncodingVersion      = "freeside.execution.admission/v9"
)

// SettingsRevisions names the stored instance and project settings revisions
// a daemon was composed from. An admission records them so each attempt says
// which settings it was admitted under: the record is per admission, not a
// pin set once per task, because a task's attempts after a restart are
// admitted under whatever revisions the new process loaded. A daemon
// composed from a settings file (the deputy) has no revisions and records
// none.
type SettingsRevisions struct {
	Instance int `json:"instance"`
	Project  int `json:"project"`
}

// Validate reports whether both revisions are set. A half-set pair names
// settings no store ever held together, so it is refused, not read as file
// settings.
func (r SettingsRevisions) Validate() error {
	if r.Instance < 1 {
		return fmt.Errorf("settings revisions instance %d: %w", r.Instance, ErrNonPositive)
	}
	if r.Project < 1 {
		return fmt.Errorf("settings revisions project %d: %w", r.Project, ErrNonPositive)
	}
	return nil
}

// AgentSelectionSource is which selection chose an admission's agent (plan
// §5.4, admission step 5): the standing lineup, a task line, or the
// alternate-agent card for one attempt.
type AgentSelectionSource string

const (
	AgentSelectionSourceLineup   AgentSelectionSource = "lineup"
	AgentSelectionSourceTaskLine AgentSelectionSource = "task_line"
	AgentSelectionSourceCard     AgentSelectionSource = "card"
)

// AllAgentSelectionSources lists every valid AgentSelectionSource; it is the
// single registration point.
var AllAgentSelectionSources = []AgentSelectionSource{
	AgentSelectionSourceLineup, AgentSelectionSourceTaskLine, AgentSelectionSourceCard,
}

func (s AgentSelectionSource) valid() bool {
	switch s {
	case AgentSelectionSourceLineup, AgentSelectionSourceTaskLine, AgentSelectionSourceCard:
		return true
	default:
		return false
	}
}

// WorkspaceHydration is an admission's recorded override of the driver's
// workspace hydration. The zero value "" is unset and valid on an admission:
// the start hydrates as the driver's composition says, which is every
// admission written before the field existed. A set value is admitted and
// content-addressed, so recovery replays the same choice and an edited row
// fails the identity check.
type WorkspaceHydration string

// WorkspaceHydrationNone skips the project image's hydration helper for one
// start: a repair task at a refused tip runs in an image whose baked manifests
// disagree with the workspace, so the helper would fail the attempt before
// the agent starts (#2336).
const WorkspaceHydrationNone WorkspaceHydration = "none"

// AllWorkspaceHydrations lists every valid set WorkspaceHydration; it is the
// single registration point.
var AllWorkspaceHydrations = []WorkspaceHydration{WorkspaceHydrationNone}

func (h WorkspaceHydration) valid() bool {
	switch h {
	case WorkspaceHydrationNone:
		return true
	default:
		return false
	}
}

// digestPinnedImage binds an image reference to one full lowercase sha256
// digest, not a tag or a merely digest-shaped prefix.
var digestPinnedImage = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)

// ImageRef is a digest-pinned OCI image reference. The pin is the contract: a
// tag is a moving target, so a record naming one would attest to an image
// nobody can identify afterwards.
type ImageRef string

// Validate reports whether the reference is digest-pinned.
func (r ImageRef) Validate() error {
	if r == "" {
		return fmt.Errorf("image ref: %w", ErrEmptyField)
	}
	if !digestPinnedImage.MatchString(string(r)) {
		return fmt.Errorf("image ref %q: %w", r, ErrImageNotDigestPinned)
	}
	return nil
}

// BaseRevision is the exact trusted base a stage ran against: the repository,
// the ref the base was resolved from, and the commit that resolution landed
// on. The vocabulary matches the publication intent's (plan §5.9 exact-base
// binding), so the base a run was admitted under and the base publication
// authors onto are stated in the same terms and can be compared.
type BaseRevision struct {
	Repo string `json:"repo"`
	// RepositoryID is the forge's canonical numeric identity for Repo. A name
	// can be transferred or reused, so a policy decision keyed on the name
	// alone (the §5.7 waiver, most sharply) can silently follow the name onto
	// a different repository; #261 established the same canonical binding for
	// mint audits. The store re-checks it against the repository's trusted
	// profile, so the pair cannot be self-asserted.
	RepositoryID int64  `json:"repository_id"`
	BaseRef      string `json:"base_ref"`
	BaseSHA      string `json:"base_sha"`
}

// Validate reports whether the base revision is well-formed. The resolved
// commit is required: a ref alone names whatever the ref points at now, which
// is not a base a later audit can reconstruct.
func (b BaseRevision) Validate() error {
	if b.Repo == "" {
		return fmt.Errorf("base revision repo: %w", ErrEmptyField)
	}
	if b.RepositoryID <= 0 {
		return fmt.Errorf("base revision repository_id %d: %w", b.RepositoryID, ErrNonPositive)
	}
	if b.BaseRef == "" {
		return fmt.Errorf("base revision base_ref: %w", ErrEmptyField)
	}
	if b.BaseSHA == "" {
		return fmt.Errorf("base revision base_sha: %w", ErrEmptyField)
	}
	return nil
}

// BackupEncryptionWaiver records that an admission ran under the plan §5.7
// Phase 1A.2 exception, naming the exact trusted numeric repository ID the
// operator waived the encryption dimension for. §5.7 requires every admission
// under the waiver to record it; the store re-gates the recorded value against
// the operator's current configuration, so a record cannot claim a waiver the
// running daemon does not hold.
type BackupEncryptionWaiver struct {
	RepositoryID int64  `json:"repository_id"`
	Reason       string `json:"reason"`
}

// Validate reports whether the waiver record is well-formed.
func (w BackupEncryptionWaiver) Validate() error {
	if w.RepositoryID <= 0 {
		return fmt.Errorf("backup encryption waiver repository_id %d: %w", w.RepositoryID, ErrNonPositive)
	}
	if w.Reason == "" {
		return fmt.Errorf("backup encryption waiver reason: %w", ErrEmptyField)
	}
	return nil
}

// ExecutionAdmission is the durable, write-once record of what admitted one
// stage attempt: the capability class the backend declared at spawn (§5.3
// capabilities are fixed at spawn), the credential containment and egress
// exposure the stage runs under (§5.4), the digest-pinned agent image, the
// digests the run is bound to, and the exact base and workspace it started
// from. It is the record #39 deferred the admitted snapshot to and the record
// a restart reconstructs a stage's bindings from, rather than re-deriving them
// from policy that may since have moved.
//
// It is written once, at the moment of admission, and never refined: an
// attempt whose admission exists but whose ExecutionExport does not is
// in flight, which is exactly the distinction restart recovery needs.
//
// ID is exported so the record serializes, but it is a content address
// computed in NewExecutionAdmission and never taken from caller input;
// Validate recomputes it, so a decoded row with a forged field fails closed at
// every boundary that re-runs it.
type ExecutionAdmission struct {
	ID           Digest       `json:"id"`
	InvocationID InvocationID `json:"invocation_id"`
	RunID        RunID        `json:"run_id"`
	StageID      StageID      `json:"stage_id"`
	AttemptID    AttemptID    `json:"attempt_id"`
	// Backend and Capabilities are the exec.Admission snapshot: the admitting
	// backend's name and the capability set it declared at that decision, not
	// its live declaration now.
	Backend      string             `json:"backend"`
	Capabilities CapabilitySnapshot `json:"capabilities"`
	// BackendConfigurationDigest binds an unattended admission to the exact
	// normalized backend configuration whose latest durable conformance proof
	// authorizes it. An attended admission may omit it because §5.7 permits
	// that mode to run on an unproven backend class.
	BackendConfigurationDigest Digest         `json:"backend_configuration_digest,omitempty"`
	OperatingMode              OperatingMode  `json:"operating_mode"`
	CredentialMode             CredentialMode `json:"credential_mode"`
	EgressProfile              EgressProfile  `json:"egress_profile"`
	CapabilityManifestDigest   *Digest        `json:"capability_manifest_digest,omitempty"`
	ImageRef                   ImageRef       `json:"image_ref"`
	SpecDigest                 Digest         `json:"spec_digest"`
	PolicyDigest               Digest         `json:"policy_digest"`
	InputDigest                Digest         `json:"input_digest"`
	// StageInputs is nil on historical pre-materialization admissions. A real
	// Phase 1A driver requires it: the snapshot binds every content role to
	// the digest the materializer must verify before process start.
	StageInputs *StageInputSnapshot `json:"stage_inputs,omitempty"`
	Base        BaseRevision        `json:"base"`
	// Workspace is an opaque workspace reference; the ward lane defines its
	// shape (§5.7). It is recorded, never interpreted here.
	Workspace string `json:"workspace"`
	// AuthIdentityID names the provider identity whose auth-store mutation
	// lease and parallelism limit govern this stage (§5.4). It is nil exactly
	// for a clean-verification stage, which reaches no provider at all.
	AuthIdentityID *AuthIdentityID `json:"auth_identity_id"`
	// TrustProfileDigest names the exact approved trust-profile revision this
	// admission was granted under, for the modes that require one. The
	// repository id alone cannot stand in for it: activating a revised profile
	// for the same repository keeps that id, so without the digest a run
	// admitted under a retired revision would keep passing after the operator
	// replaced it. Nil exactly when no profile is required.
	TrustProfileDigest *Digest `json:"trust_profile_digest"`
	// BackupEncryptionWaiver is nil in the ordinary case; a non-nil value is
	// re-gated against the operator's configured waiver at reconstruction.
	BackupEncryptionWaiver *BackupEncryptionWaiver `json:"backup_encryption_waiver"`
	// AgentBinding is the §5.4 admitted-agent snapshot (admission step 5):
	// present exactly on an admission whose selection went through an
	// admitted agent, and its presence selects the v4 encoding. Nil on every
	// admission written before the #867 cutover. The permanent legacy rule:
	// an admission carrying an AuthIdentityID but no agent binding keeps its
	// admitted identity and credential mode and is never resolved against a
	// current agent, however the tree has moved since.
	AgentBinding *AdmissionAgentBinding `json:"agent_binding,omitempty"`
	// WorkspaceHydration is unset on every admission but a start that must
	// skip the driver's hydration; a set value selects the v6 encoding. Only
	// #2336's repair path is meant to set it.
	WorkspaceHydration WorkspaceHydration `json:"workspace_hydration,omitempty"`
	// SettingsRevisions names the stored settings revisions the admitting
	// daemon was composed from; a set value selects the v7 encoding. It is
	// nil on an admission composed from a settings file and on every
	// admission written before it existed, which keep their bytes and id.
	// An edit to either record after admission doesn't change it.
	SettingsRevisions *SettingsRevisions `json:"settings_revisions,omitempty"`
	// RecipeBinding pins, by value, the recipe binding of a project with no
	// project image (#3620); a set value selects the v8 encoding. It is nil
	// on an image project's admission, which stays pinned to its recipe by
	// ImageRef, and on every admission written before it existed, which keep
	// their bytes and id. A later change to the project's recipe_binding
	// doesn't change it. It vouches for no approval: each use re-checks its
	// digest against the currently approved recipes.
	RecipeBinding *RecipeBinding `json:"recipe_binding,omitempty"`
	// ExecutionHostID names the host the launch runs on (plan §5.7
	// Placement); a set value selects the v9 encoding. It is empty on every
	// admission written before it existed, which keep their bytes and id.
	// Read it through Host, never directly, so an empty value reads as the
	// daemon's host.
	ExecutionHostID ExecutionHostID `json:"execution_host_id,omitempty"`
	AdmittedAt      time.Time       `json:"admitted_at"`
}

// Host returns the host the admission's launch runs on. An admission with no
// recorded host reads as the daemon's: every launch admitted before admission
// chose a host ran on the daemon's host, so the value is a fact about the
// record, not a guess from current state.
func (a ExecutionAdmission) Host() ExecutionHostID {
	if a.ExecutionHostID == "" {
		return DaemonHostID
	}
	return a.ExecutionHostID
}

// AdmissionAgentBinding is what §5.4 admission step 5 snapshots beyond the
// existing fields: the exact agent, launch, lineup revision, enrollment
// generation, store bytes, and egress the attempt was admitted with. The
// existing fields (identity, credential mode, endpoints, instruction
// delivery) become derivations of these; the ones the pure closure expresses
// are rechecked by the admission that records them
// (ValidateAdmissionSelectionDerivations; a binding admitted under an agent
// document has no recheck since #2599 removed the documents), while
// the image's build-to-image binding is the #867 resolver's, since no
// closure fragment carries an image reference. This value is the authority
// the derivations flow from.
type AdmissionAgentBinding struct {
	AgentDigest     Digest `json:"agent_digest"`
	LaunchDigest    Digest `json:"launch_digest"`
	TreatmentDigest Digest `json:"treatment_digest"`
	// PricingRevision is the offer's pricing revision on a binding admitted
	// under an agent, and absent on one admitted under a selection
	// (SelectionAdmitted), which no offer prices. It is omitted when empty;
	// every binding that carries one keeps its bytes and id.
	PricingRevision string `json:"pricing_revision,omitempty"`
	// LineupRevision is the control-plane revision whose lineup (or recorded
	// alternate-agent card) named the agent digest for the role.
	LineupRevision       Digest             `json:"lineup_revision"`
	EnrollmentID         ClientEnrollmentID `json:"enrollment_id"`
	EnrollmentGeneration int                `json:"enrollment_generation"`
	StoreManifestDigest  *Digest            `json:"store_manifest_digest,omitempty"`
	AuthStoreVolume      string             `json:"auth_store_volume,omitempty"`
	// EffectiveEgress is the canonical (sorted, deduplicated) allowlist of
	// authorities the writer's proxy admitted for this attempt.
	EffectiveEgress []string `json:"effective_egress"`
	// RouteModelID, RequestedEffort, and NativeEffort are the model and
	// effort the launch passes (derived from the agent's offer under an
	// agent, AgentSelection.LaunchValues under a selection), recorded so
	// exec.StartSpecFromAdmission can carry them without a closure lookup.
	// Each is omitted when empty, so a binding that passes neither keeps the
	// bytes and id it had before these fields existed. Under an agent the two
	// effort fields are present together or not at all; under a selection
	// RequestedEffort is absent, because a selection names a harness effort
	// string and no Freeside level.
	RouteModelID    string      `json:"route_model_id,omitempty"`
	RequestedEffort EffortLevel `json:"requested_effort,omitempty"`
	NativeEffort    string      `json:"native_effort,omitempty"`
	// SelectionSource is which selection chose the agent (§5.4 admission
	// step 5), and SelectionRecordID is the task line or card record that
	// chose it; the lineup has no record beyond LineupRevision. Both are
	// omitted when empty, so a binding admitted before they existed keeps
	// its bytes and id and reads as carrying no recorded source.
	SelectionSource   AgentSelectionSource `json:"selection_source,omitempty"`
	SelectionRecordID Digest               `json:"selection_record_id,omitempty"`
	// SelectionDigest, SelectionModelID, and SelectionEffort are the
	// AgentSelection admission resolved (issue #2596): its digest, its
	// catalog model id, and its harness effort string. They are present
	// together on every binding admitted since and absent together on one
	// admitted before, each omitted when empty so that binding keeps its
	// bytes and id. Since #2734 admission resolves the selection itself and
	// records its digest as AgentDigest too (SelectionAdmitted); a binding
	// whose AgentDigest names an agent keeps it and is never re-resolved.
	SelectionDigest  Digest `json:"selection_digest,omitempty"`
	SelectionModelID string `json:"selection_model_id,omitempty"`
	SelectionEffort  string `json:"selection_effort,omitempty"`
	// HarnessClient, LineageGroup, and CostOwner are the adapter's client,
	// the lineage group (the offer's under an agent, LineageGroupOf's under a
	// selection), and the identity's cost owner at admission
	// (§5.4, §7), recorded so a run's facts are read from the admission and
	// never re-derived from a tree or identity that has since moved. Each is
	// omitted when empty, so a binding admitted before they existed keeps its
	// bytes and id. HarnessClient is set on every binding admitted since; an
	// empty LineageGroup or CostOwner beside it is the offer's unknown
	// lineage or the identity's absent owner, not a missing record.
	HarnessClient HarnessClientKind `json:"harness_client,omitempty"`
	LineageGroup  string            `json:"lineage_group,omitempty"`
	CostOwner     string            `json:"cost_owner,omitempty"`
}

// Validate reports whether the binding is well-formed.
func (b AdmissionAgentBinding) Validate() error {
	for field, digest := range map[string]Digest{
		"agent_digest": b.AgentDigest, "launch_digest": b.LaunchDigest,
		"treatment_digest": b.TreatmentDigest,
		"lineup_revision":  b.LineupRevision,
	} {
		if !contentaddr.Valid(string(digest)) {
			return fmt.Errorf("admission agent binding %s %q: %w", field, digest, ErrInvalidDigest)
		}
	}
	switch {
	case b.StoreManifestDigest != nil && b.AuthStoreVolume != "":
		return fmt.Errorf("admission agent binding records both a store manifest digest and an auth store volume: %w",
			ErrInvalidAdmissionStoreBinding)
	case b.StoreManifestDigest != nil:
		if !contentaddr.Valid(string(*b.StoreManifestDigest)) {
			return fmt.Errorf("admission agent binding store_manifest_digest %q: %w",
				*b.StoreManifestDigest, ErrInvalidDigest)
		}
	case b.AuthStoreVolume == "":
		return fmt.Errorf("admission agent binding records neither a store manifest digest nor an auth store volume: %w",
			ErrInvalidAdmissionStoreBinding)
	}
	if b.EnrollmentID == "" {
		return fmt.Errorf("admission agent binding enrollment_id: %w", ErrEmptyID)
	}
	if b.EnrollmentGeneration < 1 {
		return fmt.Errorf("admission agent binding enrollment_generation %d: %w",
			b.EnrollmentGeneration, ErrNonPositive)
	}
	if len(b.EffectiveEgress) == 0 {
		return fmt.Errorf("admission agent binding effective_egress: %w", ErrEmptyField)
	}
	for i, authority := range b.EffectiveEgress {
		if authority == "" {
			return fmt.Errorf("admission agent binding effective_egress: %w", ErrEmptyField)
		}
		if i > 0 && b.EffectiveEgress[i-1] >= authority {
			return fmt.Errorf("admission agent binding effective_egress at %q: %w",
				authority, ErrKeysNotCanonical)
		}
	}
	// harness_default sends nothing, so it is recorded as the absence of
	// both fields, never as a requested value.
	if b.RequestedEffort != "" && (!b.RequestedEffort.valid() || b.RequestedEffort == EffortHarnessDefault) {
		return fmt.Errorf("admission agent binding requested_effort %q: %w",
			b.RequestedEffort, ErrInvalidEffortLevel)
	}
	if b.HarnessClient != "" && !b.HarnessClient.valid() {
		return fmt.Errorf("admission agent binding harness_client %q: %w",
			b.HarnessClient, ErrInvalidHarnessClientKind)
	}
	if err := b.validateSelectionTuple(); err != nil {
		return err
	}
	if err := b.validateAdmittedUnder(); err != nil {
		return err
	}
	return b.validateSelection()
}

// SelectionAdmitted reports whether admission resolved the binding's
// selection itself (#2734), so its agent digest is the selection digest, as
// opposed to a binding admitted under an agent document, whose agent digest
// names that agent.
func (b AdmissionAgentBinding) SelectionAdmitted() bool {
	return b.SelectionDigest != "" && b.AgentDigest == b.SelectionDigest
}

// validateAdmittedUnder holds the fields that differ between the two kinds
// of binding to their kind: one admitted under an agent carries the offer's
// pricing revision and its two effort fields together, and one admitted
// under a selection carries neither a pricing revision nor a requested
// effort level.
func (b AdmissionAgentBinding) validateAdmittedUnder() error {
	if b.SelectionAdmitted() {
		if b.PricingRevision != "" {
			return fmt.Errorf("admission agent binding pricing_revision %q under a selection: %w",
				b.PricingRevision, ErrSelectionBindingInconsistent)
		}
		if b.RequestedEffort != "" {
			return fmt.Errorf("admission agent binding requested_effort %q under a selection: %w",
				b.RequestedEffort, ErrSelectionBindingInconsistent)
		}
		return nil
	}
	if b.PricingRevision == "" {
		return fmt.Errorf("admission agent binding pricing_revision: %w", ErrEmptyField)
	}
	if (b.RequestedEffort == "") != (b.NativeEffort == "") {
		return fmt.Errorf("admission agent binding requested_effort %q with native_effort %q: %w",
			b.RequestedEffort, b.NativeEffort, ErrEmptyField)
	}
	return nil
}

// validateSelectionTuple reports whether the recorded selection is whole or
// wholly absent. Whether it is the selection the closure derives is
// validateBindingClosure's question.
func (b AdmissionAgentBinding) validateSelectionTuple() error {
	present := []bool{b.SelectionDigest != "", b.SelectionModelID != "", b.SelectionEffort != ""}
	if !slices.Contains(present, true) {
		return nil
	}
	if slices.Contains(present, false) {
		return fmt.Errorf("admission agent binding selection_digest %q, selection_model_id %q, selection_effort %q "+
			"are not present together: %w", b.SelectionDigest, b.SelectionModelID, b.SelectionEffort,
			ErrAgentSelectionInconsistent)
	}
	if !contentaddr.Valid(string(b.SelectionDigest)) {
		return fmt.Errorf("admission agent binding selection_digest %q: %w", b.SelectionDigest, ErrInvalidDigest)
	}
	return nil
}

// validateSelection reports whether the selection source and its record id
// agree. The switch dispatches on the source and omits default, so a new
// source's author decides whether it names a record.
func (b AdmissionAgentBinding) validateSelection() error {
	// An absent source is a binding admitted before the field existed. It
	// names no record either: a record id with no source says nothing about
	// what the record is.
	if b.SelectionSource == "" {
		if b.SelectionRecordID != "" {
			return fmt.Errorf("admission agent binding selection_record_id %q without a selection_source: %w",
				b.SelectionRecordID, ErrAgentSelectionInconsistent)
		}
		return nil
	}
	switch b.SelectionSource {
	case AgentSelectionSourceLineup:
		if b.SelectionRecordID != "" {
			return fmt.Errorf("admission agent binding selection_record_id %q under the lineup: %w",
				b.SelectionRecordID, ErrAgentSelectionInconsistent)
		}
		return nil
	case AgentSelectionSourceTaskLine, AgentSelectionSourceCard:
		if !contentaddr.Valid(string(b.SelectionRecordID)) {
			return fmt.Errorf("admission agent binding selection_record_id %q under %q: %w",
				b.SelectionRecordID, b.SelectionSource, ErrInvalidDigest)
		}
		return nil
	}
	return fmt.Errorf("admission agent binding selection_source %q: %w",
		b.SelectionSource, ErrInvalidAgentSelectionSource)
}

// canonicalAgentBinding detaches the binding from the caller's pointer and
// canonicalizes the egress allowlist (sorted, deduplicated), so one admitted
// configuration has exactly one byte form under the content address.
func canonicalAgentBinding(in *AdmissionAgentBinding) *AdmissionAgentBinding {
	if in == nil {
		return nil
	}
	cloned := *in
	if len(in.EffectiveEgress) > 0 {
		egress := slices.Clone(in.EffectiveEgress)
		slices.Sort(egress)
		cloned.EffectiveEgress = slices.Compact(egress)
	}
	return &cloned
}

// ExecutionAdmissionInput carries the caller-supplied fields of an
// ExecutionAdmission. It has no ID field: the identity is a content address,
// so no input path can set it.
type ExecutionAdmissionInput struct {
	InvocationID               InvocationID
	RunID                      RunID
	StageID                    StageID
	AttemptID                  AttemptID
	Backend                    string
	Capabilities               CapabilitySnapshot
	BackendConfigurationDigest Digest
	OperatingMode              OperatingMode
	CredentialMode             CredentialMode
	EgressProfile              EgressProfile
	CapabilityManifestDigest   *Digest
	ImageRef                   ImageRef
	SpecDigest                 Digest
	PolicyDigest               Digest
	InputDigest                Digest
	StageInputs                *StageInputSnapshot
	Base                       BaseRevision
	Workspace                  string
	AuthIdentityID             *AuthIdentityID
	TrustProfileDigest         *Digest
	BackupEncryptionWaiver     *BackupEncryptionWaiver
	AgentBinding               *AdmissionAgentBinding
	WorkspaceHydration         WorkspaceHydration
	SettingsRevisions          *SettingsRevisions
	RecipeBinding              *RecipeBinding
	ExecutionHostID            ExecutionHostID
	AdmittedAt                 time.Time
}

// NewExecutionAdmission builds a validated admission in canonical byte-form:
// the capability snapshot is canonicalized and detached from the caller's
// slice, optional pointers are detached, the timestamp is normalized to UTC,
// and the ID is computed last from the bound facts. Canonical form is what
// makes a retried admission of the same facts converge on the stored body
// instead of colliding under a false immutable conflict (the #33 lesson).
func NewExecutionAdmission(in ExecutionAdmissionInput) (ExecutionAdmission, error) {
	if in.BackendConfigurationDigest == UnboundBackendConfigurationDigest ||
		(in.OperatingMode == ModeUnattended && in.BackendConfigurationDigest == "") {
		return ExecutionAdmission{}, fmt.Errorf(
			"new execution admission %s under mode %q backend configuration: %w",
			in.InvocationID, in.OperatingMode, ErrConformanceConfigurationUnbound)
	}
	a := ExecutionAdmission{
		InvocationID:               in.InvocationID,
		RunID:                      in.RunID,
		StageID:                    in.StageID,
		AttemptID:                  in.AttemptID,
		Backend:                    in.Backend,
		Capabilities:               NewCapabilitySnapshot(in.Capabilities...),
		BackendConfigurationDigest: in.BackendConfigurationDigest,
		OperatingMode:              in.OperatingMode,
		CredentialMode:             in.CredentialMode,
		EgressProfile:              in.EgressProfile,
		CapabilityManifestDigest:   clonePtr(in.CapabilityManifestDigest),
		ImageRef:                   in.ImageRef,
		SpecDigest:                 in.SpecDigest,
		PolicyDigest:               in.PolicyDigest,
		InputDigest:                in.InputDigest,
		StageInputs:                cloneStageInputSnapshot(in.StageInputs),
		Base:                       in.Base,
		Workspace:                  in.Workspace,
		AuthIdentityID:             clonePtr(in.AuthIdentityID),
		TrustProfileDigest:         clonePtr(in.TrustProfileDigest),
		BackupEncryptionWaiver:     clonePtr(in.BackupEncryptionWaiver),
		AgentBinding:               canonicalAgentBinding(in.AgentBinding),
		WorkspaceHydration:         in.WorkspaceHydration,
		SettingsRevisions:          clonePtr(in.SettingsRevisions),
		RecipeBinding:              clonePtr(in.RecipeBinding),
		ExecutionHostID:            in.ExecutionHostID,
		AdmittedAt:                 in.AdmittedAt.UTC(),
	}
	id, err := a.ComputeID()
	if err != nil {
		return ExecutionAdmission{}, err
	}
	a.ID = id
	if err := a.Validate(); err != nil {
		return ExecutionAdmission{}, err
	}
	return a, nil
}

// canonicalAdmission is the versioned serialization ComputeID digests: every
// bound fact and nothing derived (ID is this value). It is a distinct type so
// adding a field to the record without deciding whether it belongs in the
// identity is a compile-visible choice, not an accident.
type canonicalAdmission struct {
	Version                    string                  `json:"version"`
	InvocationID               InvocationID            `json:"invocation_id"`
	RunID                      RunID                   `json:"run_id"`
	StageID                    StageID                 `json:"stage_id"`
	AttemptID                  AttemptID               `json:"attempt_id"`
	Backend                    string                  `json:"backend"`
	Capabilities               CapabilitySnapshot      `json:"capabilities"`
	BackendConfigurationDigest Digest                  `json:"backend_configuration_digest,omitempty"`
	OperatingMode              OperatingMode           `json:"operating_mode"`
	CredentialMode             CredentialMode          `json:"credential_mode"`
	EgressProfile              EgressProfile           `json:"egress_profile"`
	CapabilityManifestDigest   *Digest                 `json:"capability_manifest_digest,omitempty"`
	ImageRef                   ImageRef                `json:"image_ref"`
	SpecDigest                 Digest                  `json:"spec_digest"`
	PolicyDigest               Digest                  `json:"policy_digest"`
	InputDigest                Digest                  `json:"input_digest"`
	StageInputs                *StageInputSnapshot     `json:"stage_inputs,omitempty"`
	Base                       BaseRevision            `json:"base"`
	Workspace                  string                  `json:"workspace"`
	AuthIdentityID             *AuthIdentityID         `json:"auth_identity_id"`
	TrustProfileDigest         *Digest                 `json:"trust_profile_digest"`
	BackupEncryptionWaiver     *BackupEncryptionWaiver `json:"backup_encryption_waiver"`
	AgentBinding               *AdmissionAgentBinding  `json:"agent_binding,omitempty"`
	WorkspaceHydration         WorkspaceHydration      `json:"workspace_hydration,omitempty"`
	SettingsRevisions          *SettingsRevisions      `json:"settings_revisions,omitempty"`
	RecipeBinding              *RecipeBinding          `json:"recipe_binding,omitempty"`
	ExecutionHostID            ExecutionHostID         `json:"execution_host_id,omitempty"`
	AdmittedAt                 time.Time               `json:"admitted_at"`
}

// ComputeID returns the content address of the admission: a sha256 over its
// versioned canonical serialization. It canonicalizes the capability snapshot
// defensively so it is a true content address for any input; a value that also
// passes Validate is already canonical.
func (a ExecutionAdmission) ComputeID() (Digest, error) {
	version := admissionEncodingVersion
	var stageInputs *StageInputSnapshot
	if a.StageInputs != nil {
		version = admissionInputEncodingVersion
		cloned := a.StageInputs.clone()
		stageInputs = &cloned
	}
	if a.BackendConfigurationDigest != "" {
		version = admissionBackendConfigEncodingVersion
	}
	if a.AgentBinding != nil {
		version = admissionAgentEncodingVersion
	}
	if a.CapabilityManifestDigest != nil {
		version = admissionCapabilityManifestEncodingVersion
	}
	// A skipping start carries the v6 label over every earlier one.
	if a.WorkspaceHydration != "" {
		version = admissionHydrationEncodingVersion
	}
	// Checked last so an admission that names its settings revisions always
	// carries the v7 label, whatever else it binds, including a skipping
	// start.
	if a.SettingsRevisions != nil {
		version = admissionSettingsEncodingVersion
	}
	// Checked after v7 so an admission that pins a recipe binding always
	// carries the v8 label; one without keeps the label and id it had.
	if a.RecipeBinding != nil {
		version = admissionRecipeBindingEncodingVersion
	}
	// Checked after v8 so an admission that names its host always carries
	// the v9 label; one without keeps the label and id it had.
	if a.ExecutionHostID != "" {
		version = admissionExecutionHostEncodingVersion
	}
	body, err := json.Marshal(canonicalAdmission{
		Version:                    version,
		InvocationID:               a.InvocationID,
		RunID:                      a.RunID,
		StageID:                    a.StageID,
		AttemptID:                  a.AttemptID,
		Backend:                    a.Backend,
		Capabilities:               NewCapabilitySnapshot(a.Capabilities...),
		BackendConfigurationDigest: a.BackendConfigurationDigest,
		OperatingMode:              a.OperatingMode,
		CredentialMode:             a.CredentialMode,
		EgressProfile:              a.EgressProfile,
		CapabilityManifestDigest:   a.CapabilityManifestDigest,
		ImageRef:                   a.ImageRef,
		SpecDigest:                 a.SpecDigest,
		PolicyDigest:               a.PolicyDigest,
		InputDigest:                a.InputDigest,
		StageInputs:                stageInputs,
		Base:                       a.Base,
		Workspace:                  a.Workspace,
		AuthIdentityID:             a.AuthIdentityID,
		TrustProfileDigest:         a.TrustProfileDigest,
		BackupEncryptionWaiver:     a.BackupEncryptionWaiver,
		AgentBinding:               canonicalAgentBinding(a.AgentBinding),
		WorkspaceHydration:         a.WorkspaceHydration,
		SettingsRevisions:          a.SettingsRevisions,
		RecipeBinding:              a.RecipeBinding,
		ExecutionHostID:            a.ExecutionHostID,
		AdmittedAt:                 a.AdmittedAt,
	})
	if err != nil {
		return "", fmt.Errorf("execution admission id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

// Validate reports whether the admission is well-formed and its identity
// authentic. It is the reconstruction backstop the store's decode re-runs on
// every read: a row whose body was edited resolves to a different content
// address and fails here. It deliberately checks structure and identity only;
// whether the recorded class still satisfies current policy is AdmittedUnder's
// question, because that answer depends on state this value does not carry.
// The one class rule it does check is structural: the egress profile and the
// runner class agree (validateEgressClass).
func (a ExecutionAdmission) Validate() error {
	if a.InvocationID == "" {
		return fmt.Errorf("execution admission invocation_id: %w", ErrEmptyID)
	}
	if a.RunID == "" {
		return fmt.Errorf("execution admission %s run_id: %w", a.InvocationID, ErrEmptyID)
	}
	if a.StageID == "" {
		return fmt.Errorf("execution admission %s stage_id: %w", a.InvocationID, ErrEmptyID)
	}
	if a.AttemptID == "" {
		return fmt.Errorf("execution admission %s attempt_id: %w", a.InvocationID, ErrEmptyID)
	}
	if a.Backend == "" {
		return fmt.Errorf("execution admission %s backend: %w", a.InvocationID, ErrEmptyField)
	}
	if err := a.Capabilities.Validate(); err != nil {
		return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
	}
	if a.BackendConfigurationDigest != "" &&
		!contentaddr.Valid(string(a.BackendConfigurationDigest)) {
		return fmt.Errorf("execution admission %s backend_configuration_digest %q: %w",
			a.InvocationID, a.BackendConfigurationDigest, ErrConformanceConfigurationUnbound)
	}
	if a.BackendConfigurationDigest == UnboundBackendConfigurationDigest {
		return fmt.Errorf("execution admission %s backend configuration: %w",
			a.InvocationID, ErrConformanceConfigurationUnbound)
	}
	if !a.OperatingMode.valid() {
		return fmt.Errorf("execution admission %s operating_mode %q: %w",
			a.InvocationID, a.OperatingMode, ErrInvalidOperatingMode)
	}
	// The rule NewExecutionAdmission applies: an unattended admission names
	// its backend configuration. One written before that binding is no
	// longer read.
	if a.OperatingMode == ModeUnattended && a.BackendConfigurationDigest == "" {
		return fmt.Errorf("execution admission %s under mode %q backend configuration: %w",
			a.InvocationID, a.OperatingMode, ErrConformanceConfigurationUnbound)
	}
	if !a.CredentialMode.valid() {
		return fmt.Errorf("execution admission %s credential_mode %q: %w",
			a.InvocationID, a.CredentialMode, ErrInvalidCredentialMode)
	}
	if !a.EgressProfile.valid() {
		return fmt.Errorf("execution admission %s egress_profile %q: %w",
			a.InvocationID, a.EgressProfile, ErrInvalidEgressProfile)
	}
	if err := a.validateEgressClass(); err != nil {
		return err
	}
	// The daemon's host runs as the daemon owner, so it never honors the
	// Simulator or desktop-control setting (§5.7, "How an uncordoned run is
	// admitted"). The store checks a named host's run account against its
	// record on write; this refuses the case the record alone decides.
	if RunnerBackendClass(a.Backend).Uncordoned() && a.Host() == DaemonHostID {
		return fmt.Errorf("execution admission %s backend %q: %w",
			a.InvocationID, a.Backend, ErrUncordonedOnDaemonOwnerHost)
	}
	if err := a.ImageRef.Validate(); err != nil {
		return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
	}
	if a.SpecDigest == "" {
		return fmt.Errorf("execution admission %s spec_digest: %w", a.InvocationID, ErrEmptyField)
	}
	if a.PolicyDigest == "" {
		return fmt.Errorf("execution admission %s policy_digest: %w", a.InvocationID, ErrEmptyField)
	}
	if a.InputDigest == "" {
		return fmt.Errorf("execution admission %s input_digest: %w", a.InvocationID, ErrEmptyField)
	}
	if a.StageInputs != nil {
		if err := a.StageInputs.Validate(); err != nil {
			return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
		}
		if a.StageInputs.InputDigest != a.InputDigest ||
			a.StageInputs.SpecificationDigest != a.SpecDigest ||
			a.StageInputs.PolicyDigest != a.PolicyDigest {
			return fmt.Errorf("execution admission %s stage input bindings disagree: %w",
				a.InvocationID, ErrParentKeyMismatch)
		}
	}
	if err := a.Base.Validate(); err != nil {
		return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
	}
	if a.Workspace == "" {
		return fmt.Errorf("execution admission %s workspace: %w", a.InvocationID, ErrEmptyField)
	}
	if err := a.validateAuthIdentity(); err != nil {
		return err
	}
	if a.CapabilityManifestDigest != nil &&
		!contentaddr.Valid(string(*a.CapabilityManifestDigest)) {
		return fmt.Errorf("execution admission %s capability_manifest_digest %q: %w",
			a.InvocationID, *a.CapabilityManifestDigest, ErrInvalidDigest)
	}
	if err := a.validateTrustBinding(); err != nil {
		return err
	}
	if a.AgentBinding != nil {
		if err := a.AgentBinding.Validate(); err != nil {
			return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
		}
		// An agent-admitted attempt always runs under some provider identity;
		// a clean-verification stage never resolves an agent.
		if a.AuthIdentityID == nil {
			return fmt.Errorf("execution admission %s carries an agent binding with no identity: %w",
				a.InvocationID, ErrAuthIdentityInconsistent)
		}
		// Unlike the historical nil shapes the legacy reader preserves, a v4
		// admission is newly written and derives its instruction delivery
		// from the adapter (§5.4 admission step 5): an agent-bound record
		// with no vendor-instruction snapshot has lost the provenance of
		// what the attempt received, so it is an incoherent record, not
		// history. StageInputs.Validate above already refuses a snapshot
		// with no explicit delivery.
		if a.StageInputs == nil || a.StageInputs.VendorInstructions == nil {
			return fmt.Errorf(
				"execution admission %s carries an agent binding without an explicit vendor-instruction snapshot: %w",
				a.InvocationID, ErrAdmissionInconsistent)
		}
	}
	if a.WorkspaceHydration != "" && !a.WorkspaceHydration.valid() {
		return fmt.Errorf("execution admission %s workspace_hydration %q: %w",
			a.InvocationID, a.WorkspaceHydration, ErrInvalidWorkspaceHydration)
	}
	if a.SettingsRevisions != nil {
		if err := a.SettingsRevisions.Validate(); err != nil {
			return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
		}
	}
	if a.RecipeBinding != nil {
		if err := a.RecipeBinding.Validate(); err != nil {
			return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
		}
		if a.RecipeBinding.Repository != a.Base.Repo || a.RecipeBinding.RepositoryID != a.Base.RepositoryID {
			return fmt.Errorf("execution admission %s recipe binding repository %s (%d) is not the base's %s (%d): %w",
				a.InvocationID, a.RecipeBinding.Repository, a.RecipeBinding.RepositoryID,
				a.Base.Repo, a.Base.RepositoryID, ErrAdmissionInconsistent)
		}
	}
	if a.AdmittedAt.IsZero() {
		return fmt.Errorf("execution admission %s admitted_at: %w", a.InvocationID, ErrMissingTimestamp)
	}
	// admitted_at is part of the canonical encoding the id addresses: the
	// constructor normalizes to UTC and the decode path must hold the same
	// form, or one instant would yield two valid identities.
	if a.AdmittedAt.Location() != time.UTC {
		return fmt.Errorf("execution admission %s admitted_at: %w", a.InvocationID, ErrTimestampNotUTC)
	}
	if a.ID == "" {
		return fmt.Errorf("execution admission %s id: %w", a.InvocationID, ErrEmptyID)
	}
	computed, err := a.ComputeID()
	if err != nil {
		return err
	}
	if a.ID != computed {
		return fmt.Errorf("execution admission %s id, content resolves to %s: %w",
			a.ID, computed, ErrAdmissionInconsistent)
	}
	return nil
}

func cloneStageInputSnapshot(in *StageInputSnapshot) *StageInputSnapshot {
	if in == nil {
		return nil
	}
	cloned := in.clone()
	return &cloned
}

// validateEgressClass binds the egress profile to the runner class, in every
// operating mode: a host_ profile is recorded only on a class that runs under
// the cordon, and such an admission always records one, because a cordoned
// or uncordoned writer has the host's network and the ward enforces none of
// the host_ profiles (§5.4).
func (a ExecutionAdmission) validateEgressClass() error {
	underCordon := RunnerBackendClass(a.Backend).RunsUnderCordon()
	if a.EgressProfile.hostNetwork() != underCordon {
		return fmt.Errorf("execution admission %s egress_profile %q on backend %q: %w",
			a.InvocationID, a.EgressProfile, a.Backend, ErrInvalidEgressProfile)
	}
	return nil
}

// validateAuthIdentity binds the provider identity to the egress profile: a
// stage that reaches the provider runs under some identity, and a
// clean-verification stage reaches no network at all (§5.4), so naming one
// there would record an identity that was never used. A host_open run is a
// cordoned writer under an enrollment's credential, so it names one too. The
// switch omits default, so a new profile has to decide its stance here.
func (a ExecutionAdmission) validateAuthIdentity() error {
	switch a.EgressProfile {
	case EgressProviderOnly, EgressProviderRegistry, EgressProviderWebRead, EgressHostOpen:
		if a.AuthIdentityID == nil || *a.AuthIdentityID == "" {
			return fmt.Errorf("execution admission %s auth_identity_id under egress %q: %w",
				a.InvocationID, a.EgressProfile, ErrEmptyID)
		}
		return nil
	case EgressCleanVerification:
		if a.AuthIdentityID != nil {
			return fmt.Errorf("execution admission %s names an auth identity under egress %q: %w",
				a.InvocationID, a.EgressProfile, ErrAuthIdentityInconsistent)
		}
		return nil
	}
	return fmt.Errorf("execution admission %s egress_profile %q: %w",
		a.InvocationID, a.EgressProfile, ErrInvalidEgressProfile)
}

// RequiresTrustProfile reports whether this admission must be anchored to an
// approved trust-profile revision: §5.7 lists a trust profile among the
// conformance an unattended run requires, and a waiver's whole meaning is
// which repository it covers.
func (a ExecutionAdmission) RequiresTrustProfile() bool {
	return a.OperatingMode == ModeUnattended || a.BackupEncryptionWaiver != nil
}

// validateTrustBinding holds the waiver and the profile digest to the modes
// they belong to. A waiver outside unattended running is a claim on an
// exception §5.7 does not extend to that mode; a profile digest is required
// exactly where a profile is, and naming one elsewhere would invite a
// comparison against a revision the run never needed.
func (a ExecutionAdmission) validateTrustBinding() error {
	if a.BackupEncryptionWaiver != nil {
		if err := a.BackupEncryptionWaiver.Validate(); err != nil {
			return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
		}
		if a.OperatingMode != ModeUnattended {
			return fmt.Errorf("execution admission %s claims a backup encryption waiver under mode %q: %w",
				a.InvocationID, a.OperatingMode, ErrWaiverModeMismatch)
		}
	}
	switch required := a.RequiresTrustProfile(); {
	case required && (a.TrustProfileDigest == nil || *a.TrustProfileDigest == ""):
		return fmt.Errorf("execution admission %s under mode %q: trust_profile_digest: %w",
			a.InvocationID, a.OperatingMode, ErrEmptyField)
	case !required && a.TrustProfileDigest != nil:
		return fmt.Errorf("execution admission %s names a trust profile under mode %q: %w",
			a.InvocationID, a.OperatingMode, ErrTrustProfileInconsistent)
	}
	return nil
}

// AdmissionPolicy is the live authority a persisted admission is re-gated
// against at reconstruction: the capability floor current policy states per
// operating mode, and the backup-encryption waiver the operator has actually
// configured. It is passed in rather than read here, because domain holds no
// state; the store carries it on every transaction, as it does the approved
// recipe set.
type AdmissionPolicy struct {
	// Floors is the minimum capability class each operating mode requires. A
	// nil map admits nothing: an unconfigured floor is not an empty floor.
	Floors map[OperatingMode]CapabilitySnapshot
	// ApprovedCredentialModes is the set of credential containments policy has
	// approved for unattended running (§5.7 lists an approved credential mode
	// among its conformance). Enum validity is not authorization: a mode can
	// be spelled correctly and still be one nobody approved, such as the
	// Phase 2 api_key_isolated or the trusted-inputs-only local_trusted. An
	// empty set approves nothing, so an unattended admission fails closed.
	ApprovedCredentialModes []CredentialMode
	// BackupEncryptionWaiverRepositoryID is retained only while reconstructing
	// legacy waiver-posture notices. Encrypted-checkpoint builds reject new
	// admissions that carry the waiver.
	BackupEncryptionWaiverRepositoryID *int64
	// BackupHealth is the latest evaluation supplied by the configured health
	// source. Nil is not an implicit pass: unattended admission fails closed
	// when no source is configured or no signal is available.
	BackupHealth *BackupHealth
}

// AdmittedUnder re-runs the trusted admission gate over a record against
// current policy: the persisted snapshot is what the backend declared at
// spawn, and this is the only thing that says the record still describes an
// admissible run. It is the store's enforcement of the half
// ExecutionAdmission.Validate cannot check (it holds no policy), and it fails
// closed in every direction: an unconfigured floor, a class below the floor,
// or a waiver the operator does not hold.
//
// It deliberately does not re-read the backend's live declaration. §5.3 fixes
// capabilities at spawn and #39 froze the snapshot precisely so a later
// backend change cannot retroactively rewrite the admitted class; re-gating
// against a live declaration would turn an audit record into a liveness check.
func AdmittedUnder(a ExecutionAdmission, policy AdmissionPolicy) error {
	if err := a.Validate(); err != nil {
		return err
	}
	floor, ok := policy.Floors[a.OperatingMode]
	if !ok {
		return fmt.Errorf("execution admission %s operating_mode %q: %w",
			a.InvocationID, a.OperatingMode, ErrUnknownAdmissionFloor)
	}
	// This compares the recorded snapshot against the floor, not against what
	// the named backend was ever proven to declare. The conformance half lives
	// at the write boundary instead (the store's RequireBackendConformant,
	// #320): a new unattended admission must sit within the backend's current
	// durable BackendConformance record, while this re-gate keeps a snapshot
	// honest about *policy drift* without turning recorded history unreadable
	// when conformance later lapses.
	required, err := RequiredCapabilities(a.OperatingMode, RunnerBackendClass(a.Backend), floor)
	if err != nil {
		return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
	}
	if missing := MissingCapabilities(a.Capabilities, required); len(missing) > 0 {
		return fmt.Errorf("execution admission %s lacks %v: %w", a.InvocationID, missing, ErrCapabilityBelowFloor)
	}
	// §5.7 requires an approved credential mode of an unattended run.
	// attended_dev is deliberately not held to it: the plan admits the weaker
	// class there, and the dev loop is where an unapproved containment is
	// exercised on purpose.
	if a.OperatingMode == ModeUnattended && !slices.Contains(policy.ApprovedCredentialModes, a.CredentialMode) {
		return fmt.Errorf("execution admission %s runs unattended under credential mode %q: %w",
			a.InvocationID, a.CredentialMode, ErrCredentialModeNotApproved)
	}
	// Historical records may still carry §5.7's Phase 1A.2 waiver. It is inert
	// under the encrypted-checkpoint gate: RequireHealthy below includes
	// encryption, while the record's own repository binding remains an
	// internal-consistency check. The store write boundary rejects the field
	// on every new admission.
	if a.BackupEncryptionWaiver != nil {
		waived := a.BackupEncryptionWaiver.RepositoryID
		if a.Base.RepositoryID != waived {
			return fmt.Errorf("execution admission %s targets repository %d under a waiver for %d: %w",
				a.InvocationID, a.Base.RepositoryID, waived, ErrWaiverRepositoryMismatch)
		}
	}
	if a.OperatingMode == ModeUnattended {
		if policy.BackupHealth == nil {
			return fmt.Errorf("execution admission %s runs unattended: %w",
				a.InvocationID, ErrBackupHealthUnavailable)
		}
		if err := policy.BackupHealth.RequireHealthy(); err != nil {
			return fmt.Errorf("execution admission %s backup health: %w", a.InvocationID, err)
		}
	}
	return nil
}

// waiverConfiguredFor reports whether current policy configures the retired
// §5.7 backup-encryption waiver for exactly repositoryID. Only reconstruction
// of a legacy degraded-posture notice consumes it.
func waiverConfiguredFor(repositoryID int64, policy AdmissionPolicy) bool {
	configured := policy.BackupEncryptionWaiverRepositoryID
	return configured != nil && *configured == repositoryID
}

// RequiredCapabilities returns the floor a backend class must clear under a
// mode: the configured floor plus the capabilities the plan itself requires.
// The minimum is per class because §5.7 admits host-side classes under
// unattended on their own declarations rather than the ward's proofs, which
// they can never earn: the credential-free macOS verification executor, and
// the cordoned host process.
//
// Under unattended the ward class must clear the configured floor plus the
// networkless-export and enforced provider-egress proofs, so a misconfigured
// floor cannot admit an unattended record without them; the executor class
// must clear exactly its own declaration, the cordoned class exactly its
// four, and each uncordoned class exactly its UncordonedCapabilities, since
// the configured floor is the ward's; and any other class is
// refused, so an unregistered backend can never run unattended. Under
// attended_dev the configured floor applies as it always has, except that the
// executor, cordoned, and uncordoned classes have none: §5.7 lets that mode use a weaker
// class, and the admission records what was declared.
//
// The switches omit default so a new mode or a new class decides its own
// minimum in each mode.
func RequiredCapabilities(mode OperatingMode, class RunnerBackendClass, floor CapabilitySnapshot) ([]RunnerCapability, error) {
	switch mode {
	case ModeUnattended:
		switch class {
		case BackendFreshVMReadOnlyVolumeHandoff:
			return append(floor.Clone(), CapNetworklessExport, CapEnforcedProviderEgress), nil
		case BackendCredentialFreeHostVerification:
			return []RunnerCapability{CapCredentialFreeHostVerification}, nil
		case BackendCordonedHostProcess:
			return CordonedCapabilities(), nil
		case BackendUncordonedSimulatorHostProcess, BackendUncordonedDesktopHostProcess,
			BackendUncordonedSimulatorDesktopHostProcess:
			return UncordonedCapabilities(class), nil
		}
		return nil, fmt.Errorf("unattended backend class %q: %w", class, ErrInvalidRunnerBackendClass)
	case ModeAttendedDev:
		// Attended records may name test backends outside the registered
		// classes, which no conformance gate reads, so they keep the
		// configured floor rather than failing.
		switch class {
		case BackendCredentialFreeHostVerification, BackendCordonedHostProcess,
			BackendUncordonedSimulatorHostProcess, BackendUncordonedDesktopHostProcess,
			BackendUncordonedSimulatorDesktopHostProcess:
			return nil, nil
		case BackendFreshVMReadOnlyVolumeHandoff:
			return floor, nil
		}
		return floor, nil
	}
	return floor, nil
}

// ExecutionExport is the durable, write-once record of what one admitted
// attempt handed back: the base the workspace was observed at, the candidate
// head, and the digests of the manifests the ward gate verified before
// releasing the export (§5.6). It is the link the publication chain joins on —
// a publication intent's source head is checked against this record's head —
// and its absence beside an admission is what marks an attempt still in
// flight.
type ExecutionExport struct {
	InvocationID InvocationID `json:"invocation_id"`
	AdmissionID  Digest       `json:"admission_id"`
	// ObservedBaseSHA is the base the export was actually taken over, read
	// from the workspace rather than from the request, so the store can hold
	// it against the base the attempt was admitted under.
	ObservedBaseSHA string `json:"observed_base_sha"`
	HeadSHA         string `json:"head_sha"`
	ManifestDigest  Digest `json:"manifest_digest"`
	// EvidenceManifestDigest is nil when the workspace declared no evidence.
	EvidenceManifestDigest *Digest   `json:"evidence_manifest_digest"`
	CommitPlanPresent      bool      `json:"commit_plan_present"`
	RecordedAt             time.Time `json:"recorded_at"`
}

// ExecutionExportInput carries the caller-supplied fields of an
// ExecutionExport; it exists for symmetry with the admission constructor and
// to detach the optional digest from the caller's pointer.
type ExecutionExportInput struct {
	InvocationID           InvocationID
	AdmissionID            Digest
	ObservedBaseSHA        string
	HeadSHA                string
	ManifestDigest         Digest
	EvidenceManifestDigest *Digest
	CommitPlanPresent      bool
	RecordedAt             time.Time
}

// NewExecutionExport builds a validated export record in canonical byte-form,
// so a replayed record of the same handoff converges on the stored body.
func NewExecutionExport(in ExecutionExportInput) (ExecutionExport, error) {
	x := ExecutionExport{
		InvocationID:           in.InvocationID,
		AdmissionID:            in.AdmissionID,
		ObservedBaseSHA:        in.ObservedBaseSHA,
		HeadSHA:                in.HeadSHA,
		ManifestDigest:         in.ManifestDigest,
		EvidenceManifestDigest: clonePtr(in.EvidenceManifestDigest),
		CommitPlanPresent:      in.CommitPlanPresent,
		RecordedAt:             in.RecordedAt.UTC(),
	}
	if err := x.Validate(); err != nil {
		return ExecutionExport{}, err
	}
	return x, nil
}

// Validate reports whether the export record is well-formed. It checks the
// record alone; that it belongs to its admission is ValidateExportBinding's
// question, since this value does not carry the admission.
func (x ExecutionExport) Validate() error {
	if x.InvocationID == "" {
		return fmt.Errorf("execution export invocation_id: %w", ErrEmptyID)
	}
	if x.AdmissionID == "" {
		return fmt.Errorf("execution export %s admission_id: %w", x.InvocationID, ErrEmptyID)
	}
	if x.ObservedBaseSHA == "" {
		return fmt.Errorf("execution export %s observed_base_sha: %w", x.InvocationID, ErrEmptyField)
	}
	if x.HeadSHA == "" {
		return fmt.Errorf("execution export %s head_sha: %w", x.InvocationID, ErrEmptyField)
	}
	if x.ManifestDigest == "" {
		return fmt.Errorf("execution export %s manifest_digest: %w", x.InvocationID, ErrEmptyField)
	}
	if x.EvidenceManifestDigest != nil && *x.EvidenceManifestDigest == "" {
		return fmt.Errorf("execution export %s evidence_manifest_digest: %w", x.InvocationID, ErrEmptyField)
	}
	if x.RecordedAt.IsZero() {
		return fmt.Errorf("execution export %s recorded_at: %w", x.InvocationID, ErrMissingTimestamp)
	}
	// One instant has one byte form, so a replayed record converges instead of
	// colliding under a false immutable conflict.
	if x.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("execution export %s recorded_at: %w", x.InvocationID, ErrTimestampNotUTC)
	}
	return nil
}

// ValidateExportBinding reports whether an export record belongs to the
// admission it names: the same invocation, that admission's exact identity,
// and the base the workspace was observed at equal to the base the attempt was
// admitted under. A handoff that seeded a different commit than the one
// admitted is not this attempt's export, and the mismatch is refused on the
// write and again on every read, since a foreign export would let the
// publication chain bind a head to an admission that never produced it.
func ValidateExportBinding(a ExecutionAdmission, x ExecutionExport) error {
	if x.InvocationID != a.InvocationID {
		return fmt.Errorf("execution export %s under admission %s: %w",
			x.InvocationID, a.InvocationID, ErrParentKeyMismatch)
	}
	if x.AdmissionID != a.ID {
		return fmt.Errorf("execution export %s admission_id %s, admission is %s: %w",
			x.InvocationID, x.AdmissionID, a.ID, ErrParentKeyMismatch)
	}
	if x.ObservedBaseSHA != a.Base.BaseSHA {
		return fmt.Errorf("execution export %s observed base %s, admitted base %s: %w",
			x.InvocationID, x.ObservedBaseSHA, a.Base.BaseSHA, ErrExportBaseMismatch)
	}
	// An export is what the attempt handed back, so it cannot predate the
	// admission that let the attempt start. A record saying otherwise is not a
	// clock skew to tolerate; it is an audit trail that reads backwards.
	if x.RecordedAt.Before(a.AdmittedAt) {
		return fmt.Errorf("execution export %s recorded %s, admitted %s: %w",
			x.InvocationID, x.RecordedAt, a.AdmittedAt, ErrTimestampOutOfOrder)
	}
	return nil
}

// CurrentImportStart is the trusted, write-once marker that a released export
// crossed into the current-policy import lane. Private driver state can name
// that lane for replay, but only this admission-bound record can require it.
type CurrentImportStart struct {
	InvocationID InvocationID `json:"invocation_id"`
	AdmissionID  Digest       `json:"admission_id"`
}

// Validate reports whether the marker is well-formed. Its admission binding
// is checked separately because the marker does not carry that record.
func (x CurrentImportStart) Validate() error {
	if x.InvocationID == "" {
		return fmt.Errorf("current import start invocation_id: %w", ErrEmptyID)
	}
	if x.AdmissionID == "" {
		return fmt.Errorf("current import start %s admission_id: %w", x.InvocationID, ErrEmptyID)
	}
	return nil
}

// ValidateCurrentImportStartBinding requires the marker to name the exact
// immutable admission that authorized its invocation.
func ValidateCurrentImportStartBinding(a ExecutionAdmission, x CurrentImportStart) error {
	if x.InvocationID != a.InvocationID || x.AdmissionID != a.ID {
		return fmt.Errorf("current import start %s disagrees with admission %s: %w",
			x.InvocationID, a.InvocationID, ErrParentKeyMismatch)
	}
	return nil
}

// ExecutionOutcomeStatus is a non-export terminal class. Completed work is
// authenticated by ExecutionExport instead; keeping it out of this vocabulary
// makes the two authorities disjoint.
type ExecutionOutcomeStatus string

const (
	ExecutionOutcomeFailed   ExecutionOutcomeStatus = "failed"
	ExecutionOutcomeCanceled ExecutionOutcomeStatus = "canceled"
	ExecutionOutcomeLost     ExecutionOutcomeStatus = "lost"
	// ExecutionOutcomeBlocked records an implementer that stopped on a
	// typed blocked outcome: no candidate exists, the decisions live in the
	// invocation's agent claims, and the run waits on a human answer.
	ExecutionOutcomeBlocked ExecutionOutcomeStatus = "blocked"
)

// AllExecutionOutcomeStatuses is the single registration point for durable
// non-export outcomes.
var AllExecutionOutcomeStatuses = []ExecutionOutcomeStatus{
	ExecutionOutcomeFailed,
	ExecutionOutcomeCanceled,
	ExecutionOutcomeLost,
	ExecutionOutcomeBlocked,
}

func (s ExecutionOutcomeStatus) valid() bool {
	switch s {
	case ExecutionOutcomeFailed, ExecutionOutcomeCanceled, ExecutionOutcomeLost, ExecutionOutcomeBlocked:
		return true
	default:
		return false
	}
}

// ExecutionOutcome is the trusted, write-once authority for a failed,
// canceled, or proven-lost attempt. Private driver state may replay it but
// cannot mint one.
type ExecutionOutcome struct {
	InvocationID InvocationID           `json:"invocation_id"`
	AdmissionID  Digest                 `json:"admission_id"`
	Status       ExecutionOutcomeStatus `json:"status"`
	Summary      string                 `json:"summary,omitempty"`
	// Cause is present exactly on a failed outcome, where unknown means
	// nothing classified the failure. omitempty rather than a pointer keeps
	// the stored body of every other status byte-identical to the rows
	// written before causes existed, which write-once convergence compares.
	Cause FailureCause `json:"cause,omitempty"`
	// HandoffCheck names the ward handoff check behind the outcome and its
	// screened evidence. A failed outcome carries it exactly when its cause
	// is handoff_check; a lost outcome may carry it, when the check's
	// refusal is what lost the attempt, though a lost outcome still carries
	// no summary and no cause. omitempty keeps every row written without one
	// byte-identical to its stored body.
	CheckFailure *HandoffCheckFailure `json:"handoff_check,omitempty"`
	RecordedAt   time.Time            `json:"recorded_at"`
}

func (x ExecutionOutcome) Validate() error {
	if x.InvocationID == "" {
		return fmt.Errorf("execution outcome invocation_id: %w", ErrEmptyID)
	}
	if x.AdmissionID == "" {
		return fmt.Errorf("execution outcome %s admission_id: %w", x.InvocationID, ErrEmptyID)
	}
	if !x.Status.valid() {
		return fmt.Errorf("execution outcome %s status %q: %w",
			x.InvocationID, x.Status, ErrInvalidExecOutcome)
	}
	if x.Status == ExecutionOutcomeLost && x.Summary != "" {
		return fmt.Errorf("execution outcome %s lost with summary: %w",
			x.InvocationID, ErrOutcomeInconsistent)
	}
	if x.Status == ExecutionOutcomeFailed {
		if !x.Cause.valid() {
			return fmt.Errorf("execution outcome %s cause %q: %w",
				x.InvocationID, x.Cause, ErrInvalidFailureCause)
		}
	} else if x.Cause != "" {
		return fmt.Errorf("execution outcome %s %s with cause %q: %w",
			x.InvocationID, x.Status, x.Cause, ErrOutcomeInconsistent)
	}
	if err := validateOutcomeHandoffCheck(x.Status, x.Cause, x.CheckFailure); err != nil {
		return fmt.Errorf("execution outcome %s: %w", x.InvocationID, err)
	}
	if x.RecordedAt.IsZero() {
		return fmt.Errorf("execution outcome %s recorded_at: %w", x.InvocationID, ErrMissingTimestamp)
	}
	if x.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("execution outcome %s recorded_at: %w", x.InvocationID, ErrTimestampNotUTC)
	}
	return nil
}

// validateOutcomeHandoffCheck holds the rule an outcome and the card facts
// copied from it share: a failed outcome carries a handoff check exactly when
// its cause is handoff_check, a lost outcome may carry one, and no other
// status carries one.
func validateOutcomeHandoffCheck(status ExecutionOutcomeStatus, cause FailureCause, check *HandoffCheckFailure) error {
	switch {
	case status == ExecutionOutcomeFailed && cause == FailureCauseHandoffCheck:
		if check == nil {
			return fmt.Errorf("cause %q without a handoff check: %w", cause, ErrOutcomeInconsistent)
		}
	case check == nil:
		return nil
	case status == ExecutionOutcomeLost:
	default:
		return fmt.Errorf("%s with cause %q and a handoff check: %w", status, cause, ErrOutcomeInconsistent)
	}
	return check.Validate()
}

// CanonicalizeStoredRow gives a failed outcome stored before causes existed
// the cause unknown, so it reconstructs and compares like one recorded now.
func (x *ExecutionOutcome) CanonicalizeStoredRow() {
	x.Cause = CanonicalFailureCause(x.Status, x.Cause)
}

// ValidateOutcomeBinding requires the same invocation and admission, and
// forward-moving time, as the trusted admission that authorized the attempt.
func ValidateOutcomeBinding(a ExecutionAdmission, x ExecutionOutcome) error {
	if x.InvocationID != a.InvocationID || x.AdmissionID != a.ID {
		return fmt.Errorf("execution outcome %s disagrees with admission %s: %w",
			x.InvocationID, a.InvocationID, ErrParentKeyMismatch)
	}
	if x.RecordedAt.Before(a.AdmittedAt) {
		return fmt.Errorf("execution outcome %s recorded %s, admitted %s: %w",
			x.InvocationID, x.RecordedAt, a.AdmittedAt, ErrTimestampOutOfOrder)
	}
	return nil
}

// ValidateAdmissionSelectionDerivations rechecks a v4 admission whose binding
// was admitted under a selection (SelectionAdmitted) against the closure the
// selection names: the selection, the adapter it pins, the route the
// enrollment's route name resolved to, the stage's launch with the role the
// admission's stage resolves to, and the enrollment, generation, and identity
// records. Beyond the joins validateSelectionClosure shares with review
// admission, the launch must require nothing beyond the adapter's declared
// capabilities, the admitted identity and credential mode must be the
// enrollment's, the egress must stay within the route's authorities, and the
// instruction-delivery vendor must be the adapter's. The route fragment
// carries no name, so that the route is the enrollment's is the resolver's
// join (tree facts outside every digest).
func ValidateAdmissionSelectionDerivations(
	a ExecutionAdmission, selection AgentSelection, adapter AdapterFragment,
	route RouteFragment, launch LaunchSpec, role StageName,
	enrollment ClientEnrollment, generation EnrollmentGeneration, identity AuthIdentity,
) error {
	if err := a.Validate(); err != nil {
		return err
	}
	fail := func(format string, args ...any) error {
		detail := fmt.Sprintf(format, args...)
		return fmt.Errorf("execution admission %s: %s: %w",
			a.InvocationID, detail, ErrAdmissionDerivationMismatch)
	}
	binding := a.AgentBinding
	if binding == nil {
		return fail("no agent binding to recheck")
	}
	if err := validateSelectionClosure(
		fail, *binding, selection, adapter, route, launch, role, enrollment, generation, identity,
	); err != nil {
		return err
	}
	if missing := MissingLaunchCapabilities(adapter.LaunchCapabilities, launch.RequiredCapabilities()); len(missing) > 0 {
		return fail("launch requires %v beyond the adapter's declared capabilities", missing)
	}
	if a.AuthIdentityID == nil || *a.AuthIdentityID != enrollment.AuthIdentityID {
		return fail("admitted identity disagrees with enrollment identity %s", enrollment.AuthIdentityID)
	}
	if a.CredentialMode != enrollment.CredentialMode {
		return fail("credential mode %q, enrollment carries %q", a.CredentialMode, enrollment.CredentialMode)
	}
	for _, authority := range binding.EffectiveEgress {
		if !slices.Contains(route.InferenceAuthorities, authority) {
			return fail("effective egress authority %q is outside the route's authorities", authority)
		}
	}
	if a.StageInputs.VendorInstructions.Vendor != adapter.Vendor {
		return fail("instruction delivery vendor %q, adapter derives %q",
			a.StageInputs.VendorInstructions.Vendor, adapter.Vendor)
	}
	return nil
}

// validateSelectionClosure re-runs the joins a selection-admitted binding
// shares between an execution admission and a review admission: the records
// are well-formed and authentic, the binding names the selection as its
// agent digest and records its model and effort, the selection pins the
// adapter, which drives the enrollment's client and can send the effort, the
// launch is the one the binding names and is for the role's stage, the model
// and effort the launch passes are the selection's LaunchValues, the
// treatment digest is the one the closure computes, the enrollment and
// generation are the ones the binding names, and the recorded harness,
// lineage group, and cost owner are the adapter's, LineageGroupOf's, and the
// identity's. Whether the model is in the enrollment's catalog is
// ResolveAgentSelection's question at admission: a record of a past
// selection is not invalidated by a catalog that has since moved.
func validateSelectionClosure(
	fail func(format string, args ...any) error, binding AdmissionAgentBinding,
	selection AgentSelection, adapter AdapterFragment, route RouteFragment,
	launch LaunchSpec, role StageName, enrollment ClientEnrollment, generation EnrollmentGeneration,
	identity AuthIdentity,
) error {
	if err := selection.Validate(); err != nil {
		return err
	}
	if err := adapter.Validate(); err != nil {
		return err
	}
	if err := route.Validate(); err != nil {
		return err
	}
	if err := launch.Validate(); err != nil {
		return err
	}
	if !role.valid() {
		return fmt.Errorf("admitted selection binding stage role %q: %w", role, ErrInvalidStageName)
	}
	if err := enrollment.Validate(); err != nil {
		return err
	}
	if err := ValidateEnrollmentGenerationBinding(enrollment, generation); err != nil {
		return err
	}
	if !binding.SelectionAdmitted() {
		return fail("binding names agent %s, not a selection", binding.AgentDigest)
	}
	if binding.SelectionDigest != selection.Digest {
		return fail("binding records selection %s, closure resolves %s", binding.SelectionDigest, selection.Digest)
	}
	if binding.SelectionModelID != selection.ModelID || binding.SelectionEffort != selection.Effort {
		return fail("binding records selection model %q effort %q, closure resolves %q %q",
			binding.SelectionModelID, binding.SelectionEffort, selection.ModelID, selection.Effort)
	}
	if selection.AdapterDigest != adapter.Digest {
		return fail("selection pins adapter %s, closure supplies %s", selection.AdapterDigest, adapter.Digest)
	}
	if enrollment.HarnessClient != adapter.ClientKind {
		return fail("enrollment binds client %q, adapter drives %q", enrollment.HarnessClient, adapter.ClientKind)
	}
	if !sendsEffort(adapter, selection.Effort) {
		return fail("effort %q is not sendable by the selection's adapter", selection.Effort)
	}
	if binding.LaunchDigest != launch.Digest {
		return fail("binding names launch %s, closure resolves %s", binding.LaunchDigest, launch.Digest)
	}
	if launch.Stage != role {
		return fail("launch is for stage %q, the admission's stage resolves to %q", launch.Stage, role)
	}
	model, nativeEffort := selection.LaunchValues(adapter.ClientKind)
	if binding.RouteModelID != model || binding.NativeEffort != nativeEffort || binding.RequestedEffort != "" {
		return fail("binding passes model %q effort %q/%q, the selection passes %q %q",
			binding.RouteModelID, binding.RequestedEffort, binding.NativeEffort, model, nativeEffort)
	}
	treatment, err := SelectionTreatmentDigest(route, adapter, launch.Digest, selection)
	if err != nil {
		return fail("treatment: %v", err)
	}
	if binding.TreatmentDigest != treatment {
		return fail("binding records treatment %s, closure computes %s", binding.TreatmentDigest, treatment)
	}
	if selection.EnrollmentID != binding.EnrollmentID || enrollment.ID != binding.EnrollmentID {
		return fail("enrollment %s disagrees with binding %s", enrollment.ID, binding.EnrollmentID)
	}
	if generation.Ordinal != binding.EnrollmentGeneration {
		return fail("generation ordinal %d, binding names %d", generation.Ordinal, binding.EnrollmentGeneration)
	}
	if err := CheckAdmissionStoreBinding(binding, enrollment.AuthMethod, generation); err != nil {
		return fail("%v", err)
	}
	if identity.ID != enrollment.AuthIdentityID {
		return fail("identity %s is not the enrollment's identity %s", identity.ID, enrollment.AuthIdentityID)
	}
	if binding.HarnessClient != adapter.ClientKind {
		return fail("binding records harness %q, adapter drives %q", binding.HarnessClient, adapter.ClientKind)
	}
	if lineage := LineageGroupOf(adapter.ClientKind, selection.ModelID); binding.LineageGroup != lineage {
		return fail("binding records lineage group %q, the selection derives %q", binding.LineageGroup, lineage)
	}
	if binding.CostOwner != identity.CostOwner {
		return fail("binding records cost owner %q, the identity carries %q", binding.CostOwner, identity.CostOwner)
	}
	return nil
}

func AdmissionStoreBinding(method AuthMethod, generation EnrollmentGeneration) (*Digest, string, error) {
	if !method.StoreDigested() {
		return nil, generation.AuthStoreVolume, nil
	}
	if generation.StoreManifestDigest == nil {
		return nil, "", fmt.Errorf("enrollment %s generation %d: %w",
			generation.EnrollmentID, generation.Ordinal, ErrGenerationUndigested)
	}
	return new(*generation.StoreManifestDigest), "", nil
}

func CheckAdmissionStoreBinding(binding AdmissionAgentBinding, method AuthMethod, generation EnrollmentGeneration) error {
	digest, volume, err := AdmissionStoreBinding(method, generation)
	if err != nil {
		return err
	}
	if binding.AuthStoreVolume != volume {
		return fmt.Errorf("auth store volume %q, the %s generation derives %q: %w",
			binding.AuthStoreVolume, method, volume, ErrAdmissionDerivationMismatch)
	}
	if (binding.StoreManifestDigest == nil) != (digest == nil) ||
		(digest != nil && *binding.StoreManifestDigest != *digest) {
		return fmt.Errorf("store manifest %s, the %s generation derives %s: %w",
			optionalDigestText(binding.StoreManifestDigest), method, optionalDigestText(digest),
			ErrAdmissionDerivationMismatch)
	}
	return nil
}

func optionalDigestText(d *Digest) string {
	if d == nil {
		return "none"
	}
	return string(*d)
}
