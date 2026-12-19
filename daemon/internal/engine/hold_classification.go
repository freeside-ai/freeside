package engine

import (
	"errors"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type holdAction string

const (
	holdActionOperatingGate     holdAction = "operating_gate"
	holdActionInvocation        holdAction = "invocation"
	holdActionPass              holdAction = "pass"
	holdActionPassMutablePolicy holdAction = "pass_mutable_policy"
)

var allHoldActions = []holdAction{
	holdActionOperatingGate, holdActionInvocation, holdActionPass, holdActionPassMutablePolicy,
}

func (a holdAction) valid() bool {
	switch a {
	case holdActionOperatingGate, holdActionInvocation, holdActionPass, holdActionPassMutablePolicy:
		return true
	default:
		return false
	}
}

type holdClass struct {
	sentinel      error
	action        holdAction
	reason        domain.RunHoldReason
	check         domain.AdmissionCheck
	clearsOnStart bool
}

var holdClasses = []holdClass{
	{
		sentinel: domain.ErrUnattendedOperationStopped, action: holdActionOperatingGate,
		reason: domain.HoldOperationStopped,
	},
	{
		sentinel: domain.ErrBlockingSystemHealth, action: holdActionOperatingGate,
		reason: domain.HoldBlockingSystemHealth,
	},
	{
		sentinel: exec.ErrInputUnavailable, action: holdActionInvocation,
		reason: domain.HoldInputUnavailable,
	},
	{
		sentinel: ErrRunBaseLeftBranch, action: holdActionInvocation,
		reason: domain.HoldInputUnavailable,
	},
	{
		sentinel: store.ErrUpdateDrainInForce, action: holdActionInvocation,
		reason: domain.HoldUpdateDrain, clearsOnStart: true,
	},
	{
		sentinel: store.ErrExecutionPauseInForce, action: holdActionInvocation,
		reason: domain.HoldBlockingSystemHealth, clearsOnStart: true,
	},
	{
		sentinel: domain.ErrProjectNotReady, action: holdActionInvocation,
		reason: domain.HoldBlockingSystemHealth, clearsOnStart: true,
	},
	{
		sentinel: domain.ErrUsagePoolExhausted, action: holdActionInvocation,
		reason: domain.HoldUsagePoolExhausted, clearsOnStart: true,
	},
	{
		sentinel: domain.ErrMachineCapacity, action: holdActionInvocation,
		reason: domain.HoldMachineCapacity, clearsOnStart: true,
	},
	{
		sentinel: domain.ErrCordonedLaunchCap, action: holdActionInvocation,
		reason: domain.HoldCordonedLaunchCap, clearsOnStart: true,
	},
	{
		sentinel: ErrImageUpkeepPending, action: holdActionInvocation,
		reason: domain.HoldImageUpkeepPending, clearsOnStart: true,
	},
	{
		sentinel: ErrQuotaWindowExhausted, action: holdActionInvocation,
		reason: domain.HoldQuotaWindowExhausted, clearsOnStart: true,
	},
	{
		sentinel: ErrImageNotProved, action: holdActionInvocation,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: ErrCordonNotConformant, action: holdActionInvocation,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: ErrWriterClassChanged, action: holdActionInvocation,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: exec.ErrStartHostUnsupported, action: holdActionInvocation,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: store.ErrBackendNotConformant, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: domain.ErrConformanceConfigurationUnbound, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: domain.ErrAdmissionConfigurationMismatch, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: domain.ErrAdmissionExceedsConformance, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackendNotConformant,
	},
	{
		sentinel: domain.ErrBackupHealthUnavailable, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackupProtectionUnready,
	},
	{
		sentinel: domain.ErrCheckpointNotEncrypted, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackupProtectionUnready,
	},
	{
		sentinel: domain.ErrCheckpointNotCurrent, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackupProtectionUnready,
	},
	{
		sentinel: domain.ErrArtifactClosureIncomplete, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackupProtectionUnready,
	},
	{
		sentinel: domain.ErrRestoreTestStale, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackupProtectionUnready,
	},
	{
		sentinel: domain.ErrInvalidBackupHealthStatus, action: holdActionPassMutablePolicy,
		reason: domain.HoldBackupProtectionUnready,
	},
	{
		sentinel: store.ErrRepositoryUntrusted, action: holdActionPassMutablePolicy,
		reason: domain.HoldRepositoryUntrusted,
	},
	{
		sentinel: publish.ErrJanitorInactive, action: holdActionPassMutablePolicy,
		reason: domain.HoldProviderAuthorityUnavailable,
	},
	{
		sentinel: ErrProjectImageUnserved, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused,
	},
	{
		sentinel: domain.ErrWardRetired, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused,
	},
	{
		sentinel: domain.ErrWardModeWithoutProjectImage, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused,
	},
	{
		sentinel: domain.ErrGenerationIntegrityMarked, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckGenerationIntegrityMarked,
	},
	{
		sentinel: ErrEgressProfileNotEnforceable, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckEgressProfileNotEnforceable,
	},
	{
		sentinel: ErrEgressPolicyRefused, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckEgressPolicyRefused,
	},
	{
		sentinel: exec.ErrCapabilityRefused, action: holdActionPass,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckBackendCapabilityRefused,
	},
	{
		sentinel: exec.ErrPreJobRefused, action: holdActionPass,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckBackendPreJobRefused,
	},
	{
		sentinel: domain.ErrUnknownAdmissionFloor, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckAdmissionFloorUnknown,
	},
	{
		sentinel: domain.ErrCapabilityBelowFloor, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckCapabilityBelowFloor,
	},
	{
		sentinel: domain.ErrCredentialModeNotApproved, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckCredentialModeNotApproved,
	},
	{
		sentinel: domain.ErrWaiverNotConfigured, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckWaiverNotConfigured,
	},
	{
		sentinel: domain.ErrRepositoryIdentityMismatch, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckRepositoryIdentityMismatch,
	},
	{
		sentinel: ErrProjectSettingsRefused, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused,
	},
	{
		sentinel: domain.ErrPathBoundaryMismatch, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckPathBoundaryMismatch,
	},
	{
		sentinel: domain.ErrTrustProfileSuperseded, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckTrustProfileSuperseded,
	},
	{
		sentinel: domain.ErrReviewConfigurationUnapproved, action: holdActionPassMutablePolicy,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckReviewConfigurationUnapproved,
	},
	{
		sentinel: ErrAgentNotAdmissible, action: holdActionInvocation,
		reason: domain.HoldAdmissionPolicyRefused, check: domain.AdmissionCheckAgentAdmission,
	},
	{sentinel: store.ErrTaskCancellationFenced, action: holdActionInvocation},
	{sentinel: store.ErrTaskWorkflowClosed, action: holdActionInvocation},
	{sentinel: errSpecifierTriagePending, action: holdActionInvocation},
	{sentinel: ErrBaseInputsPending, action: holdActionInvocation},
	{sentinel: errStartAuthorityPending, action: holdActionInvocation},
}

func firstHoldClass(err error, keep func(holdClass) bool) (holdClass, bool) {
	for _, class := range holdClasses {
		if keep(class) && errors.Is(err, class.sentinel) {
			return class, true
		}
	}
	return holdClass{}, false
}

func matchesHoldAction(err error, actions ...holdAction) bool {
	_, ok := firstHoldClass(err, func(class holdClass) bool {
		return slices.Contains(actions, class.action)
	})
	return ok
}

func hasHoldReason(class holdClass) bool { return class.reason != "" }

func dispatchHoldReason(err error) (domain.RunHoldReason, bool) {
	class, ok := firstHoldClass(err, hasHoldReason)
	return class.reason, ok
}

func admissionRefusalDetail(err error) *domain.AdmissionRefusal {
	class, ok := firstHoldClass(err, hasHoldReason)
	if !ok || class.reason != domain.HoldAdmissionPolicyRefused {
		return nil
	}
	var agent *AgentAdmissionRefusal
	if errors.As(err, &agent) {
		refusal := agent.Refusal
		return &refusal
	}
	if class.check == "" {
		return nil
	}
	return &domain.AdmissionRefusal{Check: class.check}
}

func operatingGateHold(err error) (domain.RunHoldReason, bool) {
	class, ok := firstHoldClass(err, func(class holdClass) bool {
		return class.action == holdActionOperatingGate
	})
	return class.reason, ok
}

func invocationDispatchHold(err error) bool {
	return matchesHoldAction(err, holdActionInvocation)
}

func unattendedDispatchRefusal(err error) bool {
	return matchesHoldAction(err, holdActionPass, holdActionPassMutablePolicy)
}

func MutableAdmissionPolicyRefusal(err error) bool {
	return matchesHoldAction(err, holdActionPassMutablePolicy)
}

func holdReasonsWhere(keep func(holdClass) bool) []domain.RunHoldReason {
	var reasons []domain.RunHoldReason
	for _, class := range holdClasses {
		if keep(class) && class.reason != "" && !slices.Contains(reasons, class.reason) {
			reasons = append(reasons, class.reason)
		}
	}
	return reasons
}

var clearOnStartHoldReasons = append(
	holdReasonsWhere(func(class holdClass) bool { return class.clearsOnStart }),
	domain.HoldIdentityParallelism,
)

var refusalHoldReasons = holdReasonsWhere(func(class holdClass) bool {
	return class.action == holdActionPassMutablePolicy
})
