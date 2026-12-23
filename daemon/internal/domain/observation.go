package domain

import (
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const DefaultObservationFreshnessWindow = 30 * time.Second

type RunMilestoneKind string

const (
	MilestoneRunSubmitted             RunMilestoneKind = "run_submitted"
	MilestoneInvocationAdmitted       RunMilestoneKind = "invocation_admitted"
	MilestoneInvocationStarted        RunMilestoneKind = "invocation_started"
	MilestoneExecutionExportRecorded  RunMilestoneKind = "execution_export_recorded"
	MilestoneExecutionOutcomeRecorded RunMilestoneKind = "execution_outcome_recorded"
	MilestoneTerminalRecorded         RunMilestoneKind = "terminal_recorded"
	MilestonePublicationReady         RunMilestoneKind = "publication_ready"
	MilestonePublicationBlocked       RunMilestoneKind = "publication_blocked"
	MilestoneWorkUnitCompleted        RunMilestoneKind = "work_unit_completed"
	MilestoneVerificationStarted      RunMilestoneKind = "verification_started"
	MilestoneVerificationPassed       RunMilestoneKind = "verification_passed"
	MilestoneVerificationFailed       RunMilestoneKind = "verification_failed"
)

var AllRunMilestoneKinds = []RunMilestoneKind{
	MilestoneRunSubmitted,
	MilestoneInvocationAdmitted,
	MilestoneInvocationStarted,
	MilestoneExecutionExportRecorded,
	MilestoneExecutionOutcomeRecorded,
	MilestoneTerminalRecorded,
	MilestonePublicationReady,
	MilestonePublicationBlocked,
	MilestoneWorkUnitCompleted,
	MilestoneVerificationStarted,
	MilestoneVerificationPassed,
	MilestoneVerificationFailed,
}

func (k RunMilestoneKind) valid() bool {
	switch k {
	case MilestoneRunSubmitted, MilestoneInvocationAdmitted,
		MilestoneInvocationStarted, MilestoneExecutionExportRecorded,
		MilestoneExecutionOutcomeRecorded, MilestoneTerminalRecorded,
		MilestonePublicationReady, MilestonePublicationBlocked,
		MilestoneWorkUnitCompleted, MilestoneVerificationStarted,
		MilestoneVerificationPassed, MilestoneVerificationFailed:
		return true
	default:
		return false
	}
}

func (k RunMilestoneKind) ClearsHold() bool {
	switch k {
	case MilestoneRunSubmitted, MilestoneInvocationAdmitted,
		MilestoneInvocationStarted, MilestoneExecutionExportRecorded,
		MilestoneExecutionOutcomeRecorded, MilestoneTerminalRecorded,
		MilestonePublicationReady, MilestonePublicationBlocked,
		MilestoneWorkUnitCompleted:
		return true
	case MilestoneVerificationStarted, MilestoneVerificationPassed,
		MilestoneVerificationFailed:
		return false
	}
	return false
}

type ObservedInvocationStatus string

const (
	ObservedStatusPending   ObservedInvocationStatus = "pending"
	ObservedStatusRunning   ObservedInvocationStatus = "running"
	ObservedStatusCompleted ObservedInvocationStatus = "completed"
	ObservedStatusFailed    ObservedInvocationStatus = "failed"
	ObservedStatusCanceled  ObservedInvocationStatus = "canceled"
	ObservedStatusBlocked   ObservedInvocationStatus = "blocked"
	ObservedStatusGone      ObservedInvocationStatus = "gone"
)

var AllObservedInvocationStatuses = []ObservedInvocationStatus{
	ObservedStatusPending,
	ObservedStatusRunning,
	ObservedStatusCompleted,
	ObservedStatusFailed,
	ObservedStatusCanceled,
	ObservedStatusBlocked,
	ObservedStatusGone,
}

func (s ObservedInvocationStatus) valid() bool {
	switch s {
	case ObservedStatusPending, ObservedStatusRunning, ObservedStatusCompleted,
		ObservedStatusFailed, ObservedStatusCanceled, ObservedStatusBlocked, ObservedStatusGone:
		return true
	default:
		return false
	}
}

func (s ObservedInvocationStatus) Concluded() bool {
	switch s {
	case ObservedStatusCompleted, ObservedStatusFailed, ObservedStatusCanceled, ObservedStatusBlocked:
		return true
	case ObservedStatusPending, ObservedStatusRunning, ObservedStatusGone:
		return false
	}
	return false
}

type RunHoldReason string

const HoldScopeConflict RunHoldReason = "scope_conflict"

const (
	PublicationBlockRecipeRevoked            = "Current trust no longer approves the admitted project-image recipe."
	PublicationBlockVerification             = "Verification or current policy findings blocked production publication."
	PublicationBlockTrust                    = "Current trust state definitively blocked publication."
	PublicationBlockBaseAdvanced             = "The target base advanced after admission; rerun and reverify against the current base."
	PublicationBlockHandoffConflict          = "The target branch moved after admission, and the candidate conflicts with its current tip; Freeside cannot yet remediate at the current tip, so resolve the conflict and start a new run against the current base."
	PublicationBlockHandoffVerification      = "The target branch moved after admission, and the candidate merged into its current tip did not pass verification; Freeside cannot yet remediate at the current tip, so inspect the verification evidence and start a new run against the current base."
	PublicationBlockBaseAdvancedConflict     = "The target base advanced after admission, and the candidate conflicts with the new base; resolve the conflict and start a new run against the current base."
	PublicationBlockBaseAdvancedVerification = "The target base advanced after admission, and the candidate merged into the new base did not pass verification; inspect the verification evidence and start a new run against the current base."
	PublicationBlockBaseAdvancedRoundLimit   = "The target base advanced after admission, and the review hard round limit leaves no round to re-review the candidate against the new base; start a new run against the current base."
	PublicationBlockVerificationMemoryLimit  = "The verification container was killed at its declared memory limit; raise execution.verification_memory_mib and start a new run."

	PublicationBlockDefaultBranchRecipeUnreadablePrefix = "The default branch has no readable verification recipe at commit "
)

func PublicationBlockDefaultBranchRecipeUnreadable(commitSHA string) string {
	return fmt.Sprintf("%s%s; add a readable .freeside/verify.json to the default branch and start a new run.",
		PublicationBlockDefaultBranchRecipeUnreadablePrefix, commitSHA)
}

func IsDefaultBranchRecipeUnreadableBlock(reason string) bool {
	rest, ok := strings.CutPrefix(reason, PublicationBlockDefaultBranchRecipeUnreadablePrefix)
	if !ok {
		return false
	}
	sha, _, ok := strings.Cut(rest, ";")
	return ok && projectCommitPattern.MatchString(sha)
}

const (
	HoldOperationStopped             RunHoldReason = "operation_stopped"
	HoldBlockingSystemHealth         RunHoldReason = "blocking_system_health"
	HoldInputUnavailable             RunHoldReason = "input_unavailable"
	HoldBackendNotConformant         RunHoldReason = "backend_not_conformant"
	HoldAdmissionPolicyRefused       RunHoldReason = "admission_policy_refused"
	HoldBackupProtectionUnready      RunHoldReason = "backup_protection_unready"
	HoldRepositoryUntrusted          RunHoldReason = "repository_untrusted"
	HoldProviderAuthorityUnavailable RunHoldReason = "provider_authority_unavailable"
	HoldAttendedModeActive           RunHoldReason = "attended_mode_active"
	HoldPublicationEnvironment       RunHoldReason = "publication_environment"
	HoldExternalConflict             RunHoldReason = "external_conflict"
	HoldRecipeRevoked                RunHoldReason = "recipe_revoked"
	HoldVerificationFindings         RunHoldReason = "verification_findings"
	HoldTrustBlocked                 RunHoldReason = "trust_blocked"
	HoldBaseAdvanced                 RunHoldReason = "base_advanced"
	HoldIdentityParallelism          RunHoldReason = "identity_parallelism"
	HoldUsagePoolExhausted           RunHoldReason = "usage_pool_exhausted"
	HoldImageUpkeepPending           RunHoldReason = "image_upkeep_pending"
	HoldVerificationMemoryLimit      RunHoldReason = "verification_memory_limit"
	HoldQuotaWindowExhausted         RunHoldReason = "quota_window_exhausted"
	HoldMachineCapacity              RunHoldReason = "machine_capacity"
	HoldUpdateDrain                  RunHoldReason = "update_drain"
	HoldCordonedLaunchCap            RunHoldReason = "cordoned_launch_cap"
	HoldPrerequisitesUnmerged        RunHoldReason = "prerequisites_unmerged"
)

var AllRunHoldReasons = []RunHoldReason{
	HoldScopeConflict,
	HoldOperationStopped,
	HoldBlockingSystemHealth,
	HoldInputUnavailable,
	HoldBackendNotConformant,
	HoldAdmissionPolicyRefused,
	HoldBackupProtectionUnready,
	HoldRepositoryUntrusted,
	HoldProviderAuthorityUnavailable,
	HoldAttendedModeActive,
	HoldPublicationEnvironment,
	HoldExternalConflict,
	HoldRecipeRevoked,
	HoldVerificationFindings,
	HoldTrustBlocked,
	HoldBaseAdvanced,
	HoldIdentityParallelism,
	HoldUsagePoolExhausted,
	HoldImageUpkeepPending,
	HoldVerificationMemoryLimit,
	HoldQuotaWindowExhausted,
	HoldMachineCapacity,
	HoldUpdateDrain,
	HoldCordonedLaunchCap,
	HoldPrerequisitesUnmerged,
}

func (r RunHoldReason) valid() bool {
	switch r {
	case HoldScopeConflict, HoldOperationStopped, HoldBlockingSystemHealth, HoldInputUnavailable,
		HoldBackendNotConformant, HoldAdmissionPolicyRefused,
		HoldBackupProtectionUnready, HoldRepositoryUntrusted,
		HoldProviderAuthorityUnavailable, HoldAttendedModeActive,
		HoldPublicationEnvironment, HoldExternalConflict, HoldRecipeRevoked,
		HoldVerificationFindings, HoldTrustBlocked, HoldBaseAdvanced,
		HoldIdentityParallelism, HoldUsagePoolExhausted, HoldImageUpkeepPending,
		HoldVerificationMemoryLimit,
		HoldQuotaWindowExhausted, HoldMachineCapacity, HoldUpdateDrain, HoldCordonedLaunchCap,
		HoldPrerequisitesUnmerged:
		return true
	default:
		return false
	}
}

type AdmissionCheck string

const (
	AdmissionCheckGenerationIntegrityMarked     AdmissionCheck = "generation_integrity_marked"
	AdmissionCheckEgressProfileNotEnforceable   AdmissionCheck = "egress_profile_not_enforceable"
	AdmissionCheckEgressPolicyRefused           AdmissionCheck = "egress_policy_refused"
	AdmissionCheckBackendCapabilityRefused      AdmissionCheck = "backend_capability_refused"
	AdmissionCheckBackendPreJobRefused          AdmissionCheck = "backend_pre_job_refused"
	AdmissionCheckAdmissionFloorUnknown         AdmissionCheck = "admission_floor_unknown"
	AdmissionCheckCapabilityBelowFloor          AdmissionCheck = "capability_below_floor"
	AdmissionCheckCredentialModeNotApproved     AdmissionCheck = "credential_mode_not_approved" //nolint:gosec // G101 false positive: a check code, not a credential.
	AdmissionCheckWaiverNotConfigured           AdmissionCheck = "waiver_not_configured"
	AdmissionCheckRepositoryIdentityMismatch    AdmissionCheck = "repository_identity_mismatch"
	AdmissionCheckPathBoundaryMismatch          AdmissionCheck = "path_boundary_mismatch"
	AdmissionCheckTrustProfileSuperseded        AdmissionCheck = "trust_profile_superseded"
	AdmissionCheckReviewConfigurationUnapproved AdmissionCheck = "review_configuration_unapproved"
	AdmissionCheckAgentRole                     AdmissionCheck = "agent_role"
	AdmissionCheckAgentGate                     AdmissionCheck = "agent_gate"
	AdmissionCheckAgentLaunch                   AdmissionCheck = "agent_launch"
	AdmissionCheckAgentResolution               AdmissionCheck = "agent_resolution"
	AdmissionCheckAgentPrompt                   AdmissionCheck = "agent_prompt"
	AdmissionCheckAgentLaunchCoverage           AdmissionCheck = "agent_launch_coverage"
	AdmissionCheckAgentCredentialExpiry         AdmissionCheck = "agent_credential_expiry" //nolint:gosec // G101 false positive: a check code, not a credential.
	AdmissionCheckAgentOfferDeadline            AdmissionCheck = "agent_offer_deadline"
	AdmissionCheckAgentEgressAuthority          AdmissionCheck = "agent_egress_authority"
	AdmissionCheckAgentSnapshot                 AdmissionCheck = "agent_snapshot"
	AdmissionCheckAgentAdmission                AdmissionCheck = "agent_admission"
)

var AllAdmissionChecks = []AdmissionCheck{
	AdmissionCheckGenerationIntegrityMarked,
	AdmissionCheckEgressProfileNotEnforceable,
	AdmissionCheckEgressPolicyRefused,
	AdmissionCheckBackendCapabilityRefused,
	AdmissionCheckBackendPreJobRefused,
	AdmissionCheckAdmissionFloorUnknown,
	AdmissionCheckCapabilityBelowFloor,
	AdmissionCheckCredentialModeNotApproved,
	AdmissionCheckWaiverNotConfigured,
	AdmissionCheckRepositoryIdentityMismatch,
	AdmissionCheckPathBoundaryMismatch,
	AdmissionCheckTrustProfileSuperseded,
	AdmissionCheckReviewConfigurationUnapproved,
	AdmissionCheckAgentRole,
	AdmissionCheckAgentGate,
	AdmissionCheckAgentLaunch,
	AdmissionCheckAgentResolution,
	AdmissionCheckAgentPrompt,
	AdmissionCheckAgentLaunchCoverage,
	AdmissionCheckAgentCredentialExpiry,
	AdmissionCheckAgentOfferDeadline,
	AdmissionCheckAgentEgressAuthority,
	AdmissionCheckAgentSnapshot,
	AdmissionCheckAgentAdmission,
}

func (c AdmissionCheck) valid() bool {
	switch c {
	case AdmissionCheckGenerationIntegrityMarked, AdmissionCheckEgressProfileNotEnforceable,
		AdmissionCheckEgressPolicyRefused, AdmissionCheckBackendCapabilityRefused,
		AdmissionCheckBackendPreJobRefused, AdmissionCheckAdmissionFloorUnknown,
		AdmissionCheckCapabilityBelowFloor, AdmissionCheckCredentialModeNotApproved,
		AdmissionCheckWaiverNotConfigured, AdmissionCheckRepositoryIdentityMismatch,
		AdmissionCheckPathBoundaryMismatch, AdmissionCheckTrustProfileSuperseded,
		AdmissionCheckReviewConfigurationUnapproved,
		AdmissionCheckAgentRole, AdmissionCheckAgentGate, AdmissionCheckAgentLaunch,
		AdmissionCheckAgentResolution, AdmissionCheckAgentPrompt,
		AdmissionCheckAgentLaunchCoverage, AdmissionCheckAgentCredentialExpiry,
		AdmissionCheckAgentOfferDeadline, AdmissionCheckAgentEgressAuthority,
		AdmissionCheckAgentSnapshot, AdmissionCheckAgentAdmission:
		return true
	default:
		return false
	}
}

type AdmissionRefusal struct {
	Check        AdmissionCheck     `json:"check"`
	Agent        *string            `json:"agent"`
	LaunchStage  *StageName         `json:"launch_stage"`
	LaunchDigest *Digest            `json:"launch_digest"`
	Unserved     *AdmissionUnserved `json:"unserved"`
}

type AgentSelectionPart string

const (
	AgentSelectionPartEnrollment AgentSelectionPart = "enrollment"
	AgentSelectionPartModel      AgentSelectionPart = "model"
	AgentSelectionPartEffort     AgentSelectionPart = "effort"
)

var AllAgentSelectionParts = []AgentSelectionPart{
	AgentSelectionPartEnrollment, AgentSelectionPartModel, AgentSelectionPartEffort,
}

func (p AgentSelectionPart) valid() bool {
	switch p {
	case AgentSelectionPartEnrollment, AgentSelectionPartModel, AgentSelectionPartEffort:
		return true
	default:
		return false
	}
}

type AdmissionUnserved struct {
	Part         AgentSelectionPart  `json:"part"`
	EnrollmentID *ClientEnrollmentID `json:"enrollment_id"`
}

func (u AdmissionUnserved) Validate() error {
	if !u.Part.valid() {
		return fmt.Errorf("unserved part %q: %w", u.Part, ErrInvalidAgentSelectionPart)
	}
	if (u.Part == AgentSelectionPartEnrollment) != (u.EnrollmentID == nil) {
		return fmt.Errorf("unserved part %s names an enrollment only for a model or effort: %w",
			u.Part, ErrHoldDetailMismatch)
	}
	if u.EnrollmentID != nil && *u.EnrollmentID == "" {
		return fmt.Errorf("unserved part %s enrollment: %w", u.Part, ErrEmptyField)
	}
	return nil
}

func (r AdmissionRefusal) Validate() error {
	if !r.Check.valid() {
		return fmt.Errorf("admission refusal check %q: %w", r.Check, ErrInvalidAdmissionCheck)
	}
	if r.Agent != nil && *r.Agent == "" {
		return fmt.Errorf("admission refusal %s agent: %w", r.Check, ErrEmptyField)
	}
	if (r.LaunchStage == nil) != (r.LaunchDigest == nil) {
		return fmt.Errorf("admission refusal %s names half a launch: %w", r.Check, ErrHoldDetailMismatch)
	}
	if r.LaunchStage != nil && !r.LaunchStage.valid() {
		return fmt.Errorf("admission refusal %s launch stage %q: %w", r.Check, *r.LaunchStage, ErrInvalidStageName)
	}
	if r.LaunchDigest != nil && *r.LaunchDigest == "" {
		return fmt.Errorf("admission refusal %s launch digest: %w", r.Check, ErrEmptyField)
	}
	if r.Unserved != nil {
		if r.Check != AdmissionCheckAgentResolution {
			return fmt.Errorf("admission refusal %s names an unserved part: %w", r.Check, ErrHoldDetailMismatch)
		}
		if err := r.Unserved.Validate(); err != nil {
			return fmt.Errorf("admission refusal %s: %w", r.Check, err)
		}
	}
	return nil
}

type ImageUpkeepPending string

const (
	ImageUpkeepPendingRebuild          ImageUpkeepPending = "rebuild"
	ImageUpkeepPendingAdoptionProposal ImageUpkeepPending = "adoption_proposal"
	ImageUpkeepPendingMaintenanceTask  ImageUpkeepPending = "maintenance_task"
)

var AllImageUpkeepPendings = []ImageUpkeepPending{
	ImageUpkeepPendingRebuild, ImageUpkeepPendingAdoptionProposal, ImageUpkeepPendingMaintenanceTask,
}

func (p ImageUpkeepPending) valid() bool {
	switch p {
	case ImageUpkeepPendingRebuild, ImageUpkeepPendingAdoptionProposal, ImageUpkeepPendingMaintenanceTask:
		return true
	default:
		return false
	}
}

type ImageUpkeepHold struct {
	Pending           ImageUpkeepPending `json:"pending"`
	RefusalRecordID   *Digest            `json:"refusal_record_id"`
	ProposalItemID    *ItemID            `json:"proposal_item_id"`
	MaintenanceTaskID *TaskID            `json:"maintenance_task_id"`
}

func (h ImageUpkeepHold) Validate() error {
	if !h.Pending.valid() {
		return fmt.Errorf("image upkeep hold pending %q: %w", h.Pending, ErrInvalidImageUpkeepPending)
	}
	if (h.RefusalRecordID != nil) != (h.Pending != ImageUpkeepPendingRebuild) ||
		(h.ProposalItemID != nil) != (h.Pending == ImageUpkeepPendingAdoptionProposal) ||
		(h.MaintenanceTaskID != nil) != (h.Pending == ImageUpkeepPendingMaintenanceTask) {
		return fmt.Errorf("image upkeep hold %s names the wrong references: %w",
			h.Pending, ErrHoldDetailMismatch)
	}
	if h.RefusalRecordID != nil && !contentaddr.Valid(string(*h.RefusalRecordID)) {
		return fmt.Errorf("image upkeep hold refusal_record_id %q: %w",
			*h.RefusalRecordID, ErrHoldDetailMismatch)
	}
	if (h.ProposalItemID != nil && *h.ProposalItemID == "") ||
		(h.MaintenanceTaskID != nil && *h.MaintenanceTaskID == "") {
		return fmt.Errorf("image upkeep hold %s reference: %w", h.Pending, ErrEmptyID)
	}
	return nil
}

type QuotaWindowHold struct {
	Pool UsagePoolID `json:"pool"`
	ExhaustedMark
	AlternateAgents []AlternateAgentOffer `json:"alternate_agents"`
}

func (h QuotaWindowHold) Validate() error {
	if h.Pool == "" {
		return fmt.Errorf("quota window hold pool: %w", ErrEmptyID)
	}
	if err := h.ExhaustedMark.Validate(); err != nil {
		return fmt.Errorf("quota window hold: %w", err)
	}
	if h.ResetsAt == nil {
		return fmt.Errorf("quota window hold %s resets_at: %w", h.Window, ErrMissingTimestamp)
	}
	if h.AlternateAgents != nil {
		if err := ValidateAlternateAgentOffers(h.AlternateAgents); err != nil {
			return fmt.Errorf("quota window hold: %w", err)
		}
	}
	return nil
}

func DefinitivePublicationBlockReason(reason string) (RunHoldReason, bool) {
	switch reason {
	case PublicationBlockRecipeRevoked:
		return HoldRecipeRevoked, true
	case PublicationBlockVerification:
		return HoldVerificationFindings, true
	case PublicationBlockTrust:
		return HoldTrustBlocked, true
	case PublicationBlockBaseAdvanced, PublicationBlockHandoffConflict,
		PublicationBlockHandoffVerification, PublicationBlockBaseAdvancedConflict,
		PublicationBlockBaseAdvancedVerification, PublicationBlockBaseAdvancedRoundLimit:
		return HoldBaseAdvanced, true
	case PublicationBlockVerificationMemoryLimit:
		return HoldVerificationMemoryLimit, true
	}
	if IsDefaultBranchRecipeUnreadableBlock(reason) {
		return HoldVerificationFindings, true
	}
	return "", false
}

type RunMilestone struct {
	RunID        RunID                     `json:"run_id"`
	Kind         RunMilestoneKind          `json:"kind"`
	InvocationID *InvocationID             `json:"invocation_id"`
	Terminal     *ObservedInvocationStatus `json:"terminal"`
	Outcome      *ExecutionOutcomeStatus   `json:"outcome"`
	Reason       *RunHoldReason            `json:"reason"`
	RecordedAt   time.Time                 `json:"recorded_at"`
}

func (m RunMilestone) Validate() error {
	if m.RunID == "" {
		return fmt.Errorf("run milestone run_id: %w", ErrEmptyID)
	}
	if !m.Kind.valid() {
		return fmt.Errorf("run milestone kind %q: %w", m.Kind, ErrInvalidRunMilestoneKind)
	}
	if m.InvocationID != nil && *m.InvocationID == "" {
		return fmt.Errorf("run milestone %s invocation_id: %w", m.Kind, ErrEmptyID)
	}
	if m.RecordedAt.IsZero() {
		return fmt.Errorf("run milestone %s recorded_at: %w", m.Kind, ErrMissingTimestamp)
	}
	if m.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("run milestone %s recorded_at: %w", m.Kind, ErrTimestampNotUTC)
	}
	if m.Terminal != nil && !m.Terminal.valid() {
		return fmt.Errorf("run milestone %s terminal %q: %w",
			m.Kind, *m.Terminal, ErrInvalidObservedStatus)
	}
	if m.Outcome != nil && !m.Outcome.valid() {
		return fmt.Errorf("run milestone %s outcome %q: %w",
			m.Kind, *m.Outcome, ErrInvalidExecOutcome)
	}
	if m.Reason != nil && !m.Reason.valid() {
		return fmt.Errorf("run milestone %s reason %q: %w",
			m.Kind, *m.Reason, ErrInvalidRunHoldReason)
	}
	requireDetail := func(name string, present, want bool) error {
		if present == want {
			return nil
		}
		if want {
			return fmt.Errorf("run milestone %s requires %s: %w", m.Kind, name, ErrMilestoneDetailMismatch)
		}
		return fmt.Errorf("run milestone %s carries %s: %w", m.Kind, name, ErrMilestoneDetailMismatch)
	}
	check := func(wantInvocation, wantTerminal, wantOutcome, wantReason bool) error {
		if err := requireDetail("invocation_id", m.InvocationID != nil, wantInvocation); err != nil {
			return err
		}
		if err := requireDetail("terminal", m.Terminal != nil, wantTerminal); err != nil {
			return err
		}
		if err := requireDetail("outcome", m.Outcome != nil, wantOutcome); err != nil {
			return err
		}
		return requireDetail("reason", m.Reason != nil, wantReason)
	}
	switch m.Kind {
	case MilestoneRunSubmitted, MilestoneInvocationAdmitted,
		MilestoneInvocationStarted, MilestoneExecutionExportRecorded:
		return check(true, false, false, false)
	case MilestoneExecutionOutcomeRecorded:
		return check(true, false, true, false)
	case MilestoneTerminalRecorded:
		if err := check(true, true, false, false); err != nil {
			return err
		}
		if !m.Terminal.Concluded() && *m.Terminal != ObservedStatusGone {
			return fmt.Errorf("run milestone %s terminal %q: %w",
				m.Kind, *m.Terminal, ErrInvalidObservedStatus)
		}
		return nil
	case MilestonePublicationReady, MilestoneWorkUnitCompleted,
		MilestoneVerificationStarted, MilestoneVerificationPassed,
		MilestoneVerificationFailed:
		return check(true, false, false, false)
	case MilestonePublicationBlocked:
		return check(true, false, false, true)
	}
	return fmt.Errorf("run milestone kind %q: %w", m.Kind, ErrInvalidRunMilestoneKind)
}

type InvocationObservation struct {
	InvocationID InvocationID             `json:"invocation_id"`
	RunID        RunID                    `json:"run_id"`
	Status       ObservedInvocationStatus `json:"status"`
	Live         bool                     `json:"live"`
	ObservedAt   time.Time                `json:"observed_at"`
}

func (o InvocationObservation) Validate() error {
	if o.InvocationID == "" {
		return fmt.Errorf("invocation observation invocation_id: %w", ErrEmptyID)
	}
	if o.RunID == "" {
		return fmt.Errorf("invocation observation %s run_id: %w", o.InvocationID, ErrEmptyID)
	}
	if !o.Status.valid() {
		return fmt.Errorf("invocation observation %s status %q: %w",
			o.InvocationID, o.Status, ErrInvalidObservedStatus)
	}
	if o.ObservedAt.IsZero() {
		return fmt.Errorf("invocation observation %s observed_at: %w",
			o.InvocationID, ErrMissingTimestamp)
	}
	if o.ObservedAt.Location() != time.UTC {
		return fmt.Errorf("invocation observation %s observed_at: %w",
			o.InvocationID, ErrTimestampNotUTC)
	}
	if o.Live && (o.Status.Concluded() || o.Status == ObservedStatusGone) {
		return fmt.Errorf("invocation observation %s live with status %q: %w",
			o.InvocationID, o.Status, ErrObservationInconsistent)
	}
	return nil
}

type RunHoldObservation struct {
	RunID           RunID                `json:"run_id"`
	InvocationID    *InvocationID        `json:"invocation_id"`
	Reason          RunHoldReason        `json:"reason"`
	Detail          *AdmissionRefusal    `json:"detail"`
	ImageUpkeep     *ImageUpkeepHold     `json:"image_upkeep"`
	UsagePool       *UsagePoolID         `json:"usage_pool"`
	QuotaWindow     *QuotaWindowHold     `json:"quota_window"`
	MachineCapacity *MachineCapacityHold `json:"machine_capacity"`
	CordonedLaunch  *CordonedLaunchHold  `json:"cordoned_launch"`
	Prerequisites   *PrerequisiteHold    `json:"prerequisites"`
	FirstObservedAt time.Time            `json:"first_observed_at"`
	LastObservedAt  time.Time            `json:"last_observed_at"`
}

func (h RunHoldObservation) Validate() error {
	if h.RunID == "" {
		return fmt.Errorf("run hold observation run_id: %w", ErrEmptyID)
	}
	if h.InvocationID != nil && *h.InvocationID == "" {
		return fmt.Errorf("run hold observation %s invocation_id: %w", h.RunID, ErrEmptyID)
	}
	if !h.Reason.valid() {
		return fmt.Errorf("run hold observation %s reason %q: %w",
			h.RunID, h.Reason, ErrInvalidRunHoldReason)
	}
	if h.Detail != nil {
		if h.Reason != HoldAdmissionPolicyRefused {
			return fmt.Errorf("run hold observation %s carries a detail beside reason %q: %w",
				h.RunID, h.Reason, ErrHoldDetailMismatch)
		}
		if err := h.Detail.Validate(); err != nil {
			return fmt.Errorf("run hold observation %s: %w", h.RunID, err)
		}
	}
	if (h.ImageUpkeep != nil) != (h.Reason == HoldImageUpkeepPending) {
		return fmt.Errorf("run hold observation %s image_upkeep present=%t beside reason %q: %w",
			h.RunID, h.ImageUpkeep != nil, h.Reason, ErrHoldDetailMismatch)
	}
	if h.ImageUpkeep != nil {
		if err := h.ImageUpkeep.Validate(); err != nil {
			return fmt.Errorf("run hold observation %s: %w", h.RunID, err)
		}
	}
	if (h.UsagePool != nil) != (h.Reason == HoldUsagePoolExhausted) {
		return fmt.Errorf("run hold observation %s usage_pool present=%t beside reason %q: %w",
			h.RunID, h.UsagePool != nil, h.Reason, ErrHoldDetailMismatch)
	}
	if h.UsagePool != nil && *h.UsagePool == "" {
		return fmt.Errorf("run hold observation %s usage_pool: %w", h.RunID, ErrEmptyID)
	}
	if (h.QuotaWindow != nil) != (h.Reason == HoldQuotaWindowExhausted) {
		return fmt.Errorf("run hold observation %s quota_window present=%t beside reason %q: %w",
			h.RunID, h.QuotaWindow != nil, h.Reason, ErrHoldDetailMismatch)
	}
	if h.QuotaWindow != nil {
		if err := h.QuotaWindow.Validate(); err != nil {
			return fmt.Errorf("run hold observation %s: %w", h.RunID, err)
		}
	}
	if (h.MachineCapacity != nil) != (h.Reason == HoldMachineCapacity) {
		return fmt.Errorf("run hold observation %s machine_capacity present=%t beside reason %q: %w",
			h.RunID, h.MachineCapacity != nil, h.Reason, ErrHoldDetailMismatch)
	}
	if h.MachineCapacity != nil {
		if err := h.MachineCapacity.Validate(); err != nil {
			return fmt.Errorf("run hold observation %s: %w", h.RunID, err)
		}
	}
	if h.CordonedLaunch != nil {
		if h.Reason != HoldCordonedLaunchCap {
			return fmt.Errorf("run hold observation %s carries a cordoned_launch fact beside reason %q: %w",
				h.RunID, h.Reason, ErrHoldDetailMismatch)
		}
		if err := h.CordonedLaunch.Validate(); err != nil {
			return fmt.Errorf("run hold observation %s: %w", h.RunID, err)
		}
	}
	if (h.Prerequisites != nil) != (h.Reason == HoldPrerequisitesUnmerged) {
		return fmt.Errorf("run hold observation %s prerequisites present=%t beside reason %q: %w",
			h.RunID, h.Prerequisites != nil, h.Reason, ErrHoldDetailMismatch)
	}
	if h.Prerequisites != nil {
		if err := h.Prerequisites.Validate(); err != nil {
			return fmt.Errorf("run hold observation %s: %w", h.RunID, err)
		}
	}
	for name, ts := range map[string]time.Time{
		"first_observed_at": h.FirstObservedAt,
		"last_observed_at":  h.LastObservedAt,
	} {
		if ts.IsZero() {
			return fmt.Errorf("run hold observation %s %s: %w", h.RunID, name, ErrMissingTimestamp)
		}
		if ts.Location() != time.UTC {
			return fmt.Errorf("run hold observation %s %s: %w", h.RunID, name, ErrTimestampNotUTC)
		}
	}
	if h.LastObservedAt.Before(h.FirstObservedAt) {
		return fmt.Errorf("run hold observation %s span reads backwards: %w",
			h.RunID, ErrTimestampOutOfOrder)
	}
	return nil
}

type RunHoldSpan struct {
	RunID           RunID         `json:"run_id"`
	InvocationID    *InvocationID `json:"invocation_id"`
	Reason          RunHoldReason `json:"reason"`
	FirstObservedAt time.Time     `json:"first_observed_at"`
	LastObservedAt  time.Time     `json:"last_observed_at"`
	ClearedAt       *time.Time    `json:"cleared_at"`
}

func (s RunHoldSpan) Validate() error {
	if s.RunID == "" {
		return fmt.Errorf("run hold span run_id: %w", ErrEmptyID)
	}
	if s.InvocationID != nil && *s.InvocationID == "" {
		return fmt.Errorf("run hold span %s invocation_id: %w", s.RunID, ErrEmptyID)
	}
	if !s.Reason.valid() {
		return fmt.Errorf("run hold span %s reason %q: %w",
			s.RunID, s.Reason, ErrInvalidRunHoldReason)
	}
	checkInstant := func(name string, at time.Time) error {
		if at.IsZero() {
			return fmt.Errorf("run hold span %s %s: %w", s.RunID, name, ErrMissingTimestamp)
		}
		if at.Location() != time.UTC {
			return fmt.Errorf("run hold span %s %s: %w", s.RunID, name, ErrTimestampNotUTC)
		}
		return nil
	}
	if err := checkInstant("first_observed_at", s.FirstObservedAt); err != nil {
		return err
	}
	if err := checkInstant("last_observed_at", s.LastObservedAt); err != nil {
		return err
	}
	if s.LastObservedAt.Before(s.FirstObservedAt) {
		return fmt.Errorf("run hold span %s observation reads backwards: %w",
			s.RunID, ErrTimestampOutOfOrder)
	}
	if s.ClearedAt == nil {
		return nil
	}
	if err := checkInstant("cleared_at", *s.ClearedAt); err != nil {
		return err
	}
	if s.ClearedAt.Before(s.LastObservedAt) {
		return fmt.Errorf("run hold span %s cleared before its last observation: %w",
			s.RunID, ErrTimestampOutOfOrder)
	}
	return nil
}

type InvocationLiveness string

const (
	LivenessLive       InvocationLiveness = "observed_live"
	LivenessIdle       InvocationLiveness = "observed_idle"
	LivenessGap        InvocationLiveness = "observation_gap"
	LivenessTerminal   InvocationLiveness = "terminal"
	LivenessUnobserved InvocationLiveness = "never_observed"
)

var AllInvocationLivenesses = []InvocationLiveness{
	LivenessLive,
	LivenessIdle,
	LivenessGap,
	LivenessTerminal,
	LivenessUnobserved,
}

func DeriveInvocationLiveness(
	obs *InvocationObservation, asOf time.Time, window time.Duration,
) InvocationLiveness {
	switch {
	case obs == nil:
		return LivenessUnobserved
	case obs.Status.Concluded():
		return LivenessTerminal
	case obs.ObservedAt.After(asOf):
		return LivenessGap
	case asOf.Sub(obs.ObservedAt) > window:
		return LivenessGap
	case obs.Live:
		return LivenessLive
	default:
		return LivenessIdle
	}
}

type RunObservation struct {
	RunID       RunID                   `json:"run_id"`
	Milestones  []RunMilestone          `json:"milestones"`
	Hold        *RunHoldObservation     `json:"hold"`
	Invocations []InvocationObservation `json:"invocations"`
}

func (o RunObservation) Validate() error {
	if o.RunID == "" {
		return fmt.Errorf("run observation run_id: %w", ErrEmptyID)
	}
	for i, m := range o.Milestones {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("run observation milestones[%d]: %w", i, err)
		}
		if m.RunID != o.RunID {
			return fmt.Errorf("run observation milestones[%d] names run %q: %w",
				i, m.RunID, ErrParentKeyMismatch)
		}
	}
	if o.Hold != nil {
		if err := o.Hold.Validate(); err != nil {
			return fmt.Errorf("run observation hold: %w", err)
		}
		if o.Hold.RunID != o.RunID {
			return fmt.Errorf("run observation hold names run %q: %w",
				o.Hold.RunID, ErrParentKeyMismatch)
		}
	}
	for i, obs := range o.Invocations {
		if err := obs.Validate(); err != nil {
			return fmt.Errorf("run observation invocations[%d]: %w", i, err)
		}
		if obs.RunID != o.RunID {
			return fmt.Errorf("run observation invocations[%d] names run %q: %w",
				i, obs.RunID, ErrParentKeyMismatch)
		}
	}
	return nil
}

func (o RunObservation) SubmittedAt() (time.Time, bool) {
	for _, m := range o.Milestones {
		if m.Kind == MilestoneRunSubmitted {
			return m.RecordedAt, true
		}
	}
	return time.Time{}, false
}

func (o RunObservation) ConcludedAt() (time.Time, bool) {
	var (
		latest time.Time
		found  bool
	)
	for _, m := range o.Milestones {
		switch m.Kind {
		case MilestoneTerminalRecorded, MilestonePublicationReady,
			MilestonePublicationBlocked, MilestoneWorkUnitCompleted:
			if m.RecordedAt.After(latest) {
				latest = m.RecordedAt
				found = true
			}
		case MilestoneRunSubmitted, MilestoneInvocationAdmitted,
			MilestoneInvocationStarted, MilestoneExecutionExportRecorded,
			MilestoneExecutionOutcomeRecorded, MilestoneVerificationStarted,
			MilestoneVerificationPassed, MilestoneVerificationFailed:
		}
	}
	return latest, found
}

func (o RunObservation) Elapsed(asOf time.Time) (time.Duration, bool) {
	submitted, ok := o.SubmittedAt()
	if !ok {
		return 0, false
	}
	end := asOf
	if concluded, ok := o.ConcludedAt(); ok {
		end = concluded
	}
	if end.Before(submitted) {
		return 0, false
	}
	return end.Sub(submitted), true
}

func (o RunObservation) LastObservedAt() (time.Time, bool) {
	var (
		latest time.Time
		found  bool
	)
	consider := func(ts time.Time) {
		if ts.After(latest) {
			latest = ts
			found = true
		}
	}
	for _, m := range o.Milestones {
		consider(m.RecordedAt)
	}
	if o.Hold != nil {
		consider(o.Hold.LastObservedAt)
	}
	for _, obs := range o.Invocations {
		consider(obs.ObservedAt)
	}
	return latest, found
}

type RunOutcome string

const (
	RunOutcomeUnobserved RunOutcome = "unobserved"
	RunOutcomePending    RunOutcome = "pending"
	RunOutcomePublished  RunOutcome = "published"
	RunOutcomeBlocked    RunOutcome = "blocked"
	RunOutcomeFailed     RunOutcome = "failed"
	RunOutcomeLost       RunOutcome = "lost"
	RunOutcomeCompleted  RunOutcome = "completed"
	RunOutcomeHandedOff  RunOutcome = "handed_off"
	RunOutcomeStopped    RunOutcome = "stopped"
	RunOutcomeAbandoned  RunOutcome = "abandoned"
)

var AllRunOutcomes = []RunOutcome{
	RunOutcomeUnobserved,
	RunOutcomePending,
	RunOutcomePublished,
	RunOutcomeBlocked,
	RunOutcomeFailed,
	RunOutcomeLost,
	RunOutcomeCompleted,
	RunOutcomeHandedOff,
	RunOutcomeStopped,
	RunOutcomeAbandoned,
}

func (o RunOutcome) valid() bool {
	switch o {
	case RunOutcomeUnobserved, RunOutcomePending, RunOutcomePublished,
		RunOutcomeBlocked, RunOutcomeFailed, RunOutcomeLost, RunOutcomeCompleted,
		RunOutcomeHandedOff, RunOutcomeStopped, RunOutcomeAbandoned:
		return true
	default:
		return false
	}
}

type RunConclusion struct {
	Outcome  RunOutcome
	Reason   *RunHoldReason
	Terminal *ObservedInvocationStatus
	Final    bool
}

func (c RunConclusion) Validate() error {
	if !c.Outcome.valid() {
		return fmt.Errorf("run conclusion outcome %q: %w", c.Outcome, ErrInvalidRunOutcome)
	}
	check := func(wantReason, wantTerminal, wantFinal bool) error {
		switch {
		case (c.Reason != nil) != wantReason:
			return fmt.Errorf("run conclusion %s reason: %w", c.Outcome, ErrRunOutcomeDetailMismatch)
		case (c.Terminal != nil) != wantTerminal:
			return fmt.Errorf("run conclusion %s terminal: %w", c.Outcome, ErrRunOutcomeDetailMismatch)
		case c.Final != wantFinal:
			return fmt.Errorf("run conclusion %s final: %w", c.Outcome, ErrRunOutcomeDetailMismatch)
		}
		if c.Reason != nil && !c.Reason.valid() {
			return fmt.Errorf("run conclusion %s reason %q: %w",
				c.Outcome, *c.Reason, ErrInvalidRunHoldReason)
		}
		if c.Terminal != nil && !c.Terminal.valid() {
			return fmt.Errorf("run conclusion %s terminal %q: %w",
				c.Outcome, *c.Terminal, ErrInvalidObservedStatus)
		}
		return nil
	}
	switch c.Outcome {
	case RunOutcomeUnobserved, RunOutcomePending:
		return check(false, false, false)
	case RunOutcomePublished, RunOutcomeCompleted,
		RunOutcomeHandedOff, RunOutcomeStopped, RunOutcomeAbandoned:
		return check(false, false, true)
	case RunOutcomeBlocked:
		return check(true, false, true)
	case RunOutcomeFailed, RunOutcomeLost:
		return check(false, true, true)
	}
	return fmt.Errorf("run conclusion outcome %q: %w", c.Outcome, ErrInvalidRunOutcome)
}

func ConcludeRun(observation RunObservation) RunConclusion {
	if len(observation.Milestones) == 0 {
		if hasNonterminalInvocation(observation.Invocations) {
			return RunConclusion{Outcome: RunOutcomePending}
		}
		return RunConclusion{Outcome: RunOutcomeUnobserved}
	}
	var (
		terminal           *ObservedInvocationStatus
		terminalInvocation InvocationID
		blocked            *RunHoldReason
		published          bool
		completed          bool
	)
	for _, milestone := range observation.Milestones {
		switch milestone.Kind {
		case MilestonePublicationReady:
			published = true
		case MilestoneWorkUnitCompleted:
			completed = true
		case MilestonePublicationBlocked:
			blocked = milestone.Reason
		case MilestoneTerminalRecorded:
			terminal = milestone.Terminal
			terminalInvocation = *milestone.InvocationID
		case MilestoneInvocationAdmitted, MilestoneInvocationStarted:
			if terminal != nil && *milestone.InvocationID != terminalInvocation {
				terminal = nil
			}
		case MilestoneRunSubmitted, MilestoneExecutionExportRecorded,
			MilestoneExecutionOutcomeRecorded, MilestoneVerificationStarted,
			MilestoneVerificationPassed, MilestoneVerificationFailed:
		}
	}
	switch {
	case completed:
		return RunConclusion{Outcome: RunOutcomeCompleted, Final: true}
	case blocked != nil:
		return RunConclusion{Outcome: RunOutcomeBlocked, Reason: blocked, Final: true}
	case published:
		return RunConclusion{Outcome: RunOutcomePublished, Final: true}
	case terminal == nil:
		return RunConclusion{Outcome: RunOutcomePending}
	}
	outcome, final := concludeTerminalOutcome(*terminal)
	if !final {
		return RunConclusion{Outcome: outcome}
	}
	return RunConclusion{Outcome: outcome, Terminal: terminal, Final: true}
}

func hasNonterminalInvocation(observations []InvocationObservation) bool {
	for _, obs := range observations {
		switch obs.Status {
		case ObservedStatusPending, ObservedStatusRunning:
			return true
		case ObservedStatusCompleted, ObservedStatusFailed,
			ObservedStatusCanceled, ObservedStatusBlocked, ObservedStatusGone:
		}
	}
	return false
}

type RunEnding struct {
	HandedOff bool
	Stopped   bool
	Abandoned bool
}

func SettleRunConclusion(
	run Run, conclusion RunConclusion, observation RunObservation, ending RunEnding,
) RunConclusion {
	switch {
	case conclusion.Final:
		return conclusion
	case ending.HandedOff:
		return RunConclusion{Outcome: RunOutcomeHandedOff, Final: true}
	case ending.Stopped:
		return RunConclusion{Outcome: RunOutcomeStopped, Final: true}
	case ending.Abandoned && !attemptInFlight(run, observation.Invocations):
		return RunConclusion{Outcome: RunOutcomeAbandoned, Final: true}
	}
	return conclusion
}

func attemptInFlight(run Run, observations []InvocationObservation) bool {
	attempts := make(map[InvocationID]bool)
	for _, stage := range run.Stages {
		for _, attempt := range stage.Attempts {
			attempts[attempt.InvocationID] = true
		}
	}
	var owned []InvocationObservation
	for _, obs := range observations {
		if attempts[obs.InvocationID] {
			owned = append(owned, obs)
		}
	}
	return hasNonterminalInvocation(owned)
}

func concludeTerminalOutcome(terminal ObservedInvocationStatus) (RunOutcome, bool) {
	switch terminal {
	case ObservedStatusCompleted, ObservedStatusBlocked:
		return RunOutcomePending, false
	case ObservedStatusFailed, ObservedStatusCanceled:
		return RunOutcomeFailed, true
	case ObservedStatusGone:
		return RunOutcomeLost, true
	case ObservedStatusPending, ObservedStatusRunning:
		return RunOutcomePending, false
	}
	return RunOutcomePending, false
}

func PublicationReadyStands(observation RunObservation) bool {
	lastReady, lastBlock := -1, -1
	for index, milestone := range observation.Milestones {
		switch milestone.Kind {
		case MilestonePublicationReady:
			lastReady = index
		case MilestonePublicationBlocked:
			lastBlock = index
		case MilestoneRunSubmitted, MilestoneInvocationAdmitted,
			MilestoneInvocationStarted, MilestoneExecutionExportRecorded,
			MilestoneExecutionOutcomeRecorded, MilestoneTerminalRecorded,
			MilestoneWorkUnitCompleted, MilestoneVerificationStarted,
			MilestoneVerificationPassed, MilestoneVerificationFailed:
		}
	}
	return lastReady >= 0 && lastReady > lastBlock
}

type RunLifecycle string

const (
	RunLifecycleActive   RunLifecycle = "active"
	RunLifecycleFinished RunLifecycle = "finished"
)

var AllRunLifecycles = []RunLifecycle{RunLifecycleActive, RunLifecycleFinished}

func (l RunLifecycle) valid() bool {
	switch l {
	case RunLifecycleActive, RunLifecycleFinished:
		return true
	default:
		return false
	}
}

func LifecycleOf(conclusion RunConclusion, superseded bool) RunLifecycle {
	if superseded {
		return RunLifecycleFinished
	}
	switch conclusion.Outcome {
	case RunOutcomeCompleted, RunOutcomeFailed, RunOutcomeLost, RunOutcomeUnobserved,
		RunOutcomeHandedOff, RunOutcomeStopped, RunOutcomeAbandoned:
		return RunLifecycleFinished
	case RunOutcomePending, RunOutcomePublished, RunOutcomeBlocked:
		return RunLifecycleActive
	}
	return RunLifecycleFinished
}
