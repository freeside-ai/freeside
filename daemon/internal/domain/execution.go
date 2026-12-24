package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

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
	admissionExecutionModeEncodingVersion      = "freeside.execution.admission/v10"
	admissionNoImageEncodingVersion            = "freeside.execution.admission/v11"
)

type SettingsRevisions struct {
	Instance int `json:"instance"`
	Project  int `json:"project"`
}

func (r SettingsRevisions) Validate() error {
	if r.Instance < 1 {
		return fmt.Errorf("settings revisions instance %d: %w", r.Instance, ErrNonPositive)
	}
	if r.Project < 1 {
		return fmt.Errorf("settings revisions project %d: %w", r.Project, ErrNonPositive)
	}
	return nil
}

type AgentSelectionSource string

const (
	AgentSelectionSourceLineup   AgentSelectionSource = "lineup"
	AgentSelectionSourceTaskLine AgentSelectionSource = "task_line"
	AgentSelectionSourceCard     AgentSelectionSource = "card"
)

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

type WorkspaceHydration string

const WorkspaceHydrationNone WorkspaceHydration = "none"

var AllWorkspaceHydrations = []WorkspaceHydration{WorkspaceHydrationNone}

func (h WorkspaceHydration) valid() bool {
	switch h {
	case WorkspaceHydrationNone:
		return true
	default:
		return false
	}
}

var digestPinnedImage = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)

type ImageRef string

func (r ImageRef) Validate() error {
	if r == "" {
		return fmt.Errorf("image ref: %w", ErrEmptyField)
	}
	if !digestPinnedImage.MatchString(string(r)) {
		return fmt.Errorf("image ref %q: %w", r, ErrImageNotDigestPinned)
	}
	return nil
}

type BaseRevision struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
	BaseRef      string `json:"base_ref"`
	BaseSHA      string `json:"base_sha"`
}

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

type BackupEncryptionWaiver struct {
	RepositoryID int64  `json:"repository_id"`
	Reason       string `json:"reason"`
}

func (w BackupEncryptionWaiver) Validate() error {
	if w.RepositoryID <= 0 {
		return fmt.Errorf("backup encryption waiver repository_id %d: %w", w.RepositoryID, ErrNonPositive)
	}
	if w.Reason == "" {
		return fmt.Errorf("backup encryption waiver reason: %w", ErrEmptyField)
	}
	return nil
}

type ExecutionAdmission struct {
	ID                         Digest                  `json:"id"`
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
	ImageRef                   *ImageRef               `json:"image_ref"`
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
	ExecutionMode              ExecutionMode           `json:"execution_mode,omitempty"`
	AdmittedAt                 time.Time               `json:"admitted_at"`
}

func (a ExecutionAdmission) Host() ExecutionHostID {
	if a.ExecutionHostID == "" {
		return DaemonHostID
	}
	return a.ExecutionHostID
}

type AdmissionAgentBinding struct {
	AgentDigest          Digest               `json:"agent_digest"`
	LaunchDigest         Digest               `json:"launch_digest"`
	TreatmentDigest      Digest               `json:"treatment_digest"`
	PricingRevision      string               `json:"pricing_revision,omitempty"`
	LineupRevision       Digest               `json:"lineup_revision"`
	EnrollmentID         ClientEnrollmentID   `json:"enrollment_id"`
	EnrollmentGeneration int                  `json:"enrollment_generation"`
	StoreManifestDigest  *Digest              `json:"store_manifest_digest,omitempty"`
	AuthStoreVolume      string               `json:"auth_store_volume,omitempty"`
	EffectiveEgress      []string             `json:"effective_egress"`
	RouteModelID         string               `json:"route_model_id,omitempty"`
	RequestedEffort      EffortLevel          `json:"requested_effort,omitempty"`
	NativeEffort         string               `json:"native_effort,omitempty"`
	SelectionSource      AgentSelectionSource `json:"selection_source,omitempty"`
	SelectionRecordID    Digest               `json:"selection_record_id,omitempty"`
	SelectionDigest      Digest               `json:"selection_digest,omitempty"`
	SelectionModelID     string               `json:"selection_model_id,omitempty"`
	SelectionEffort      string               `json:"selection_effort,omitempty"`
	HarnessClient        HarnessClientKind    `json:"harness_client,omitempty"`
	LineageGroup         string               `json:"lineage_group,omitempty"`
	CostOwner            string               `json:"cost_owner,omitempty"`
}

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

func (b AdmissionAgentBinding) SelectionAdmitted() bool {
	return b.SelectionDigest != "" && b.AgentDigest == b.SelectionDigest
}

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

func (b AdmissionAgentBinding) validateSelection() error {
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
	ImageRef                   *ImageRef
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
	ExecutionMode              ExecutionMode
	AdmittedAt                 time.Time
}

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
		ImageRef:                   clonePtr(in.ImageRef),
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
		ExecutionMode:              in.ExecutionMode,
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
	ImageRef                   *ImageRef               `json:"image_ref"`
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
	ExecutionMode              ExecutionMode           `json:"execution_mode,omitempty"`
	AdmittedAt                 time.Time               `json:"admitted_at"`
}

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
	if a.WorkspaceHydration != "" {
		version = admissionHydrationEncodingVersion
	}
	if a.SettingsRevisions != nil {
		version = admissionSettingsEncodingVersion
	}
	if a.RecipeBinding != nil {
		version = admissionRecipeBindingEncodingVersion
	}
	if a.ExecutionHostID != "" {
		version = admissionExecutionHostEncodingVersion
	}
	if a.ExecutionMode != "" {
		version = admissionExecutionModeEncodingVersion
	}
	if a.ImageRef == nil {
		version = admissionNoImageEncodingVersion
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
		ExecutionMode:              a.ExecutionMode,
		AdmittedAt:                 a.AdmittedAt,
	})
	if err != nil {
		return "", fmt.Errorf("execution admission id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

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
	if RunnerBackendClass(a.Backend).Uncordoned() && a.Host() == DaemonHostID {
		return fmt.Errorf("execution admission %s backend %q: %w",
			a.InvocationID, a.Backend, ErrUncordonedOnDaemonOwnerHost)
	}
	if err := a.validateImage(); err != nil {
		return err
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
		if a.AuthIdentityID == nil {
			return fmt.Errorf("execution admission %s carries an agent binding with no identity: %w",
				a.InvocationID, ErrAuthIdentityInconsistent)
		}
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
	if err := a.validateExecutionMode(); err != nil {
		return err
	}
	if a.AdmittedAt.IsZero() {
		return fmt.Errorf("execution admission %s admitted_at: %w", a.InvocationID, ErrMissingTimestamp)
	}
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

func (a ExecutionAdmission) validateEgressClass() error {
	underCordon := RunnerBackendClass(a.Backend).RunsUnderCordon()
	if a.EgressProfile.hostNetwork() != underCordon {
		return fmt.Errorf("execution admission %s egress_profile %q on backend %q: %w",
			a.InvocationID, a.EgressProfile, a.Backend, ErrInvalidEgressProfile)
	}
	return nil
}

func (a ExecutionAdmission) validateImage() error {
	if a.ImageRef != nil {
		if err := a.ImageRef.Validate(); err != nil {
			return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
		}
		return nil
	}
	if !LaunchesWithoutImage(RunnerBackendClass(a.Backend), a.RecipeBinding) {
		return fmt.Errorf("execution admission %s backend %q image ref: %w", a.InvocationID, a.Backend, ErrEmptyField)
	}
	return nil
}

func LaunchesWithoutImage(class RunnerBackendClass, recipe *RecipeBinding) bool {
	return recipe != nil && class.RunsUnderCordon()
}

func (a ExecutionAdmission) validateExecutionMode() error {
	if a.ExecutionMode == "" {
		return nil
	}
	if !a.ExecutionMode.valid() {
		return fmt.Errorf("execution admission %s execution_mode %q: %w",
			a.InvocationID, a.ExecutionMode, ErrInvalidExecutionMode)
	}
	if a.ExecutionMode == ExecutionModeWard && RunnerBackendClass(a.Backend).RunsUnderCordon() {
		return fmt.Errorf("execution admission %s execution_mode %q on backend %q: %w",
			a.InvocationID, a.ExecutionMode, a.Backend, ErrWardModeUnderCordon)
	}
	return nil
}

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

func (a ExecutionAdmission) RequiresTrustProfile() bool {
	return a.OperatingMode == ModeUnattended || a.BackupEncryptionWaiver != nil
}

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

type AdmissionPolicy struct {
	Floors                             map[OperatingMode]CapabilitySnapshot
	ApprovedCredentialModes            []CredentialMode
	BackupEncryptionWaiverRepositoryID *int64
	BackupHealth                       *BackupHealth
}

func AdmittedUnder(a ExecutionAdmission, policy AdmissionPolicy) error {
	if err := a.Validate(); err != nil {
		return err
	}
	floor, ok := policy.Floors[a.OperatingMode]
	if !ok {
		return fmt.Errorf("execution admission %s operating_mode %q: %w",
			a.InvocationID, a.OperatingMode, ErrUnknownAdmissionFloor)
	}
	required, err := RequiredCapabilities(a.OperatingMode, RunnerBackendClass(a.Backend), floor)
	if err != nil {
		return fmt.Errorf("execution admission %s: %w", a.InvocationID, err)
	}
	if missing := MissingCapabilities(a.Capabilities, required); len(missing) > 0 {
		return fmt.Errorf("execution admission %s lacks %v: %w", a.InvocationID, missing, ErrCapabilityBelowFloor)
	}
	if a.OperatingMode == ModeUnattended && !slices.Contains(policy.ApprovedCredentialModes, a.CredentialMode) {
		return fmt.Errorf("execution admission %s runs unattended under credential mode %q: %w",
			a.InvocationID, a.CredentialMode, ErrCredentialModeNotApproved)
	}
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

func waiverConfiguredFor(repositoryID int64, policy AdmissionPolicy) bool {
	configured := policy.BackupEncryptionWaiverRepositoryID
	return configured != nil && *configured == repositoryID
}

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

type ExecutionExport struct {
	InvocationID           InvocationID `json:"invocation_id"`
	AdmissionID            Digest       `json:"admission_id"`
	ObservedBaseSHA        string       `json:"observed_base_sha"`
	HeadSHA                string       `json:"head_sha"`
	ManifestDigest         Digest       `json:"manifest_digest"`
	EvidenceManifestDigest *Digest      `json:"evidence_manifest_digest"`
	CommitPlanPresent      bool         `json:"commit_plan_present"`
	RecordedAt             time.Time    `json:"recorded_at"`
}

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
	if x.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("execution export %s recorded_at: %w", x.InvocationID, ErrTimestampNotUTC)
	}
	return nil
}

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
	if x.RecordedAt.Before(a.AdmittedAt) {
		return fmt.Errorf("execution export %s recorded %s, admitted %s: %w",
			x.InvocationID, x.RecordedAt, a.AdmittedAt, ErrTimestampOutOfOrder)
	}
	return nil
}

type CurrentImportStart struct {
	InvocationID InvocationID `json:"invocation_id"`
	AdmissionID  Digest       `json:"admission_id"`
}

func (x CurrentImportStart) Validate() error {
	if x.InvocationID == "" {
		return fmt.Errorf("current import start invocation_id: %w", ErrEmptyID)
	}
	if x.AdmissionID == "" {
		return fmt.Errorf("current import start %s admission_id: %w", x.InvocationID, ErrEmptyID)
	}
	return nil
}

func ValidateCurrentImportStartBinding(a ExecutionAdmission, x CurrentImportStart) error {
	if x.InvocationID != a.InvocationID || x.AdmissionID != a.ID {
		return fmt.Errorf("current import start %s disagrees with admission %s: %w",
			x.InvocationID, a.InvocationID, ErrParentKeyMismatch)
	}
	return nil
}

type LaunchPromptBinding struct {
	InvocationID InvocationID `json:"invocation_id"`
	PromptDigest Digest       `json:"prompt_digest"`
	BoundAt      time.Time    `json:"bound_at"`
}

func (b LaunchPromptBinding) Validate() error {
	if b.InvocationID == "" {
		return fmt.Errorf("launch prompt binding invocation_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(b.PromptDigest)) {
		return fmt.Errorf("launch prompt binding %s prompt_digest %q: %w", b.InvocationID, b.PromptDigest, ErrInvalidDigest)
	}
	if b.BoundAt.IsZero() {
		return fmt.Errorf("launch prompt binding %s bound_at: %w", b.InvocationID, ErrMissingTimestamp)
	}
	if b.BoundAt.Location() != time.UTC {
		return fmt.Errorf("launch prompt binding %s bound_at: %w", b.InvocationID, ErrTimestampNotUTC)
	}
	return nil
}

type ExecutionOutcomeStatus string

const (
	ExecutionOutcomeFailed   ExecutionOutcomeStatus = "failed"
	ExecutionOutcomeCanceled ExecutionOutcomeStatus = "canceled"
	ExecutionOutcomeLost     ExecutionOutcomeStatus = "lost"
	ExecutionOutcomeBlocked  ExecutionOutcomeStatus = "blocked"
)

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

type ExecutionOutcome struct {
	InvocationID InvocationID           `json:"invocation_id"`
	AdmissionID  Digest                 `json:"admission_id"`
	Status       ExecutionOutcomeStatus `json:"status"`
	Summary      string                 `json:"summary,omitempty"`
	Cause        FailureCause           `json:"cause,omitempty"`
	CheckFailure *HandoffCheckFailure   `json:"handoff_check,omitempty"`
	RecordedAt   time.Time              `json:"recorded_at"`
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

func (x *ExecutionOutcome) CanonicalizeStoredRow() {
	x.Cause = CanonicalFailureCause(x.Status, x.Cause)
}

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
	if enrollment.AuthMethod.SignsInPerHost() && generation.ExecutionHostID != a.Host() {
		return fail("it runs on host %q, the sign-in is host %q's", a.Host(), generation.ExecutionHostID)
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
