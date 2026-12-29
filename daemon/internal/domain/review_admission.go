package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type OccurrenceReview struct {
	Deadline   time.Time `json:"deadline"`
	Occurrence Digest    `json:"occurrence"`
	Facts      Digest    `json:"facts"`
}

type ReviewAdmission struct {
	Automation     *OccurrenceReview     `json:"automation,omitempty"`
	InvocationID   InvocationID          `json:"invocation_id"`
	RunID          RunID                 `json:"run_id"`
	Role           RoleName              `json:"role"`
	AuthIdentityID AuthIdentityID        `json:"auth_identity_id"`
	LineageGroup   string                `json:"lineage_group"`
	AgentBinding   AdmissionAgentBinding `json:"agent_binding"`
	AdmittedAt     time.Time             `json:"admitted_at"`

	RunnerClass     RunnerBackendClass `json:"runner_class,omitempty"`
	ExecutionHostID ExecutionHostID    `json:"execution_host_id,omitempty"`
}

func NewReviewAdmission(admission ReviewAdmission) (ReviewAdmission, error) {
	admission.AdmittedAt = admission.AdmittedAt.UTC()
	admission.AgentBinding = *canonicalAgentBinding(&admission.AgentBinding)
	if admission.Class() == BackendFreshVMReadOnlyVolumeHandoff && admission.Host() == DaemonHostID {
		admission.RunnerClass, admission.ExecutionHostID = "", ""
	}
	if err := admission.Validate(); err != nil {
		return ReviewAdmission{}, err
	}
	return admission, nil
}

func (a ReviewAdmission) Class() RunnerBackendClass {
	if a.RunnerClass == "" {
		return BackendFreshVMReadOnlyVolumeHandoff
	}
	return a.RunnerClass
}

func (a ReviewAdmission) Host() ExecutionHostID {
	if a.ExecutionHostID == "" {
		return DaemonHostID
	}
	return a.ExecutionHostID
}

func (a ReviewAdmission) Cordoned() bool { return a.Class() == BackendCordonedHostProcess }

func (a ReviewAdmission) validatePlacement() error {
	switch {
	case a.RunnerClass == "" && a.ExecutionHostID == "":
	case a.RunnerClass == BackendCordonedHostProcess && a.ExecutionHostID == DaemonHostID:
	default:
		return fmt.Errorf("review admission %s runs class %q on host %q, and a review runs warded "+
			"or cordoned on the daemon's host: %w",
			a.InvocationID, a.RunnerClass, a.ExecutionHostID, ErrReviewAdmissionInvalid)
	}
	return nil
}

func (a ReviewAdmission) Validate() error {
	switch {
	case a.InvocationID == "":
		return fmt.Errorf("review admission invocation_id: %w", ErrEmptyID)
	case a.Automation != nil && (a.Automation.Deadline.IsZero() || a.Automation.Deadline.Location() != time.UTC ||
		a.RunID != "" || a.Role != RoleReviewer || !a.Cordoned() || a.AgentBinding.SelectionSource != AgentSelectionSourceLineup || !contentaddr.Valid(string(a.Automation.Occurrence)) || !contentaddr.Valid(string(a.Automation.Facts))):
		return ErrReviewAdmissionInvalid
	case a.RunID == "" && a.Automation == nil:
		return fmt.Errorf("review admission run_id: %w", ErrEmptyID)
	case a.Role != RoleReviewer && a.Role != RoleShadowReviewer:
		return fmt.Errorf("review admission role %q: %w", a.Role, ErrInvalidRoleName)
	case a.AuthIdentityID == "":
		return fmt.Errorf("review admission auth_identity_id: %w", ErrEmptyID)
	case a.AdmittedAt.IsZero():
		return fmt.Errorf("review admission admitted_at: %w", ErrMissingTimestamp)
	case a.AdmittedAt.Location() != time.UTC:
		return fmt.Errorf("review admission admitted_at: %w", ErrTimestampNotUTC)
	}
	if err := a.validatePlacement(); err != nil {
		return err
	}
	if err := a.AgentBinding.Validate(); err != nil {
		return fmt.Errorf("review admission %s: %w", a.InvocationID, err)
	}
	switch {
	case a.AgentBinding.RouteModelID == "" || a.AgentBinding.NativeEffort == "":
		return fmt.Errorf("review admission %s model and effort: %w", a.InvocationID, ErrEmptyField)
	case a.AgentBinding.SelectionSource != AgentSelectionSourceLineup &&
		a.AgentBinding.SelectionSource != AgentSelectionSourceTaskLine:
		return fmt.Errorf("review admission %s selection_source %q: %w",
			a.InvocationID, a.AgentBinding.SelectionSource, ErrReviewAdmissionInvalid)
	}
	return nil
}

func (a ReviewAdmission) Equal(b ReviewAdmission) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

func (a ReviewAdmission) ModelConfiguration() string {
	return a.AgentBinding.RouteModelID + "/" + a.AgentBinding.NativeEffort
}

const ReviewProviderUnknown = "unknown"

func (a ReviewAdmission) ProviderLabel() string {
	if a.LineageGroup == "" {
		return ReviewProviderUnknown
	}
	return a.LineageGroup
}

type reviewAttribution struct {
	admission    *ReviewAdmission
	invocationID InvocationID
	runID        RunID
	role         RoleName
}

func (a reviewAttribution) validate(kind string) error {
	if a.admission == nil {
		return fmt.Errorf("%s admission: %w", kind, ErrEmptyField)
	}
	if err := a.admission.Validate(); err != nil {
		return fmt.Errorf("%s: %w", kind, err)
	}
	switch {
	case a.admission.InvocationID != a.invocationID:
		return fmt.Errorf("%s admission names invocation %q: %w",
			kind, a.admission.InvocationID, ErrParentKeyMismatch)
	case a.admission.RunID != a.runID:
		return fmt.Errorf("%s admission names run %q: %w", kind, a.admission.RunID, ErrParentKeyMismatch)
	case a.admission.Role != a.role:
		return fmt.Errorf("%s admission is for role %q, want %q: %w",
			kind, a.admission.Role, a.role, ErrReviewAdmissionInvalid)
	}
	return nil
}

func (a reviewAttribution) providerLabel() string { return a.admission.ProviderLabel() }

func (a reviewAttribution) modelConfigurationLabel() string {
	return a.admission.ModelConfiguration()
}

func detachedReviewAdmission(admission *ReviewAdmission) *ReviewAdmission {
	if admission == nil {
		return nil
	}
	detached := *admission
	detached.AdmittedAt = detached.AdmittedAt.UTC()
	detached.AgentBinding = *canonicalAgentBinding(&detached.AgentBinding)
	return &detached
}

func ValidateReviewAdmissionDerivations(
	a ReviewAdmission, selection AgentSelection, adapter AdapterFragment,
	route RouteFragment, launch LaunchSpec,
	enrollment ClientEnrollment, generation EnrollmentGeneration, identity AuthIdentity,
) error {
	if err := a.Validate(); err != nil {
		return err
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("review admission %s: %s: %w",
			a.InvocationID, fmt.Sprintf(format, args...), ErrAdmissionDerivationMismatch)
	}
	stage, ok := a.Role.Stage()
	if !ok {
		return fail("role %q runs in no ward stage", a.Role)
	}
	if err := validateSelectionClosure(
		fail, a.AgentBinding, selection, adapter, route, launch, stage, enrollment, generation, identity,
	); err != nil {
		return err
	}
	if enrollment.AuthMethod.SignsInPerHost() && generation.ExecutionHostID != a.Host() {
		return fail("it runs on host %q, the sign-in is host %q's", a.Host(), generation.ExecutionHostID)
	}
	if a.AuthIdentityID != enrollment.AuthIdentityID {
		return fail("admitted identity disagrees with enrollment identity %s", enrollment.AuthIdentityID)
	}
	if lineage := LineageGroupOf(adapter.ClientKind, selection.ModelID); a.LineageGroup != lineage {
		return fail("lineage group %q, the selection derives %q", a.LineageGroup, lineage)
	}
	return nil
}
