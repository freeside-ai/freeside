package exec

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type StageDriver interface {
	Start(ctx context.Context, id domain.InvocationID, spec StartSpec) error
	Inspect(ctx context.Context, id domain.InvocationID) (Inspection, error)
	Stream(ctx context.Context, id domain.InvocationID) (io.ReadCloser, error)
	Cancel(ctx context.Context, id domain.InvocationID) error
	Collect(ctx context.Context, id domain.InvocationID) (StageResult, error)
}

type Inspection struct {
	Status Status `json:"status"`
	Live   bool   `json:"live"`
}

func (i Inspection) Validate() error {
	if !i.Status.valid() {
		return fmt.Errorf("inspection status %q: %w", i.Status, ErrInvalidStatus)
	}
	if i.Live && (i.Status.Terminal() || i.Status == StatusGone) {
		return fmt.Errorf("inspection status %q reported live: %w", i.Status, ErrInvalidStatus)
	}
	return nil
}

type StartSpec struct {
	RunID              domain.RunID               `json:"run_id"`
	StageID            domain.StageID             `json:"stage_id"`
	AttemptID          domain.AttemptID           `json:"attempt_id"`
	InputDigest        domain.Digest              `json:"input_digest"`
	SpecDigest         domain.Digest              `json:"spec_digest"`
	PolicyDigest       domain.Digest              `json:"policy_digest"`
	Base               domain.BaseRevision        `json:"base"`
	Workspace          string                     `json:"workspace"`
	ImageRef           *domain.ImageRef           `json:"image_ref"`
	CredentialMode     domain.CredentialMode      `json:"credential_mode"`
	EgressProfile      domain.EgressProfile       `json:"egress_profile"`
	AuthIdentityID     domain.AuthIdentityID      `json:"auth_identity_id"`
	AdmissionID        domain.Digest              `json:"admission_id"`
	StageInputs        *domain.StageInputSnapshot `json:"stage_inputs,omitempty"`
	RouteModelID       string                     `json:"route_model_id,omitempty"`
	NativeEffort       string                     `json:"native_effort,omitempty"`
	WorkspaceHydration domain.WorkspaceHydration  `json:"workspace_hydration,omitempty"`
	BackendClass       domain.RunnerBackendClass  `json:"runner_class,omitempty"`
	ExecutionHostID    domain.ExecutionHostID     `json:"execution_host_id,omitempty"`
}

func StartSpecFromAdmission(a domain.ExecutionAdmission) StartSpec {
	spec := StartSpec{
		RunID:              a.RunID,
		StageID:            a.StageID,
		AttemptID:          a.AttemptID,
		InputDigest:        a.InputDigest,
		SpecDigest:         a.SpecDigest,
		PolicyDigest:       a.PolicyDigest,
		Base:               a.Base,
		Workspace:          a.Workspace,
		ImageRef:           cloneImageRef(a.ImageRef),
		CredentialMode:     a.CredentialMode,
		EgressProfile:      a.EgressProfile,
		AdmissionID:        a.ID,
		StageInputs:        cloneStageInputSnapshot(a.StageInputs),
		WorkspaceHydration: a.WorkspaceHydration,
		BackendClass:       domain.RunnerBackendClass(a.Backend),
		ExecutionHostID:    a.ExecutionHostID,
	}
	if a.AuthIdentityID != nil {
		spec.AuthIdentityID = *a.AuthIdentityID
	}
	if a.AgentBinding != nil {
		spec.RouteModelID = a.AgentBinding.RouteModelID
		spec.NativeEffort = a.AgentBinding.NativeEffort
	}
	return spec
}

func cloneImageRef(ref *domain.ImageRef) *domain.ImageRef {
	if ref == nil {
		return nil
	}
	cloned := *ref
	return &cloned
}

func cloneStageInputSnapshot(in *domain.StageInputSnapshot) *domain.StageInputSnapshot {
	if in == nil {
		return nil
	}
	cloned := *in
	if in.VendorInstructions != nil {
		vendor := *in.VendorInstructions
		if in.VendorInstructions.Digest != nil {
			digest := *in.VendorInstructions.Digest
			vendor.Digest = &digest
		}
		cloned.VendorInstructions = &vendor
	}
	if in.ConversationDigest != nil {
		digest := *in.ConversationDigest
		cloned.ConversationDigest = &digest
	}
	cloned.PriorArtifactDigests = slices.Clone(in.PriorArtifactDigests)
	cloned.ImageInputDigests = slices.Clone(in.ImageInputDigests)
	cloned.Attachments = slices.Clone(in.Attachments)
	return &cloned
}

func (s StartSpec) Clone() StartSpec {
	s.ImageRef = cloneImageRef(s.ImageRef)
	s.StageInputs = cloneStageInputSnapshot(s.StageInputs)
	return s
}

type StageResult struct {
	InvocationID domain.InvocationID         `json:"invocation_id"`
	Status       Status                      `json:"status"`
	HeadSHA      string                      `json:"head_sha"`
	Artifacts    []domain.Digest             `json:"artifacts"`
	Summary      string                      `json:"summary"`
	Cause        domain.FailureCause         `json:"cause,omitempty"`
	QuotaRefusal *domain.QuotaRefusal        `json:"quota_refusal,omitempty"`
	CheckFailure *domain.HandoffCheckFailure `json:"handoff_check,omitempty"`
	Usage        []UsageMeasurement          `json:"usage"`
	ClaudeUsage  *ClaudeUsageCapture         `json:"claude_usage,omitempty"`
}

func (r StageResult) Validate() error {
	if r.InvocationID == "" {
		return fmt.Errorf("stage result invocation_id: %w", domain.ErrEmptyID)
	}
	if !r.Status.valid() {
		return fmt.Errorf("stage result status %q: %w", r.Status, ErrInvalidStatus)
	}
	if !r.Status.Terminal() {
		return fmt.Errorf("stage result status %q: %w", r.Status, ErrNonTerminalResult)
	}
	if r.Cause != "" {
		if r.Status != StatusFailed {
			return fmt.Errorf("stage result status %q with cause %q: %w",
				r.Status, r.Cause, ErrCauseWithoutFailure)
		}
		if err := r.Cause.Validate(); err != nil {
			return fmt.Errorf("stage result: %w", err)
		}
	}
	if r.QuotaRefusal != nil {
		if r.Cause != domain.FailureCauseQuota {
			return fmt.Errorf("stage result cause %q with a quota refusal: %w",
				r.Cause, ErrQuotaRefusalWithoutQuota)
		}
		if err := r.QuotaRefusal.Validate(); err != nil {
			return fmt.Errorf("stage result: %w", err)
		}
	}
	if (r.Cause == domain.FailureCauseHandoffCheck) != (r.CheckFailure != nil) {
		return fmt.Errorf("stage result cause %q: %w", r.Cause, ErrHandoffCheckWithoutCause)
	}
	if r.CheckFailure != nil {
		if err := r.CheckFailure.Validate(); err != nil {
			return fmt.Errorf("stage result: %w", err)
		}
	}
	for i, d := range r.Artifacts {
		if d == "" {
			return fmt.Errorf("stage result artifacts[%d]: %w", i, domain.ErrEmptyID)
		}
	}
	for i, measurement := range r.Usage {
		if err := measurement.Validate(); err != nil {
			return fmt.Errorf("stage result usage[%d]: %w", i, err)
		}
	}
	if r.ClaudeUsage != nil {
		if err := r.ClaudeUsage.Validate(); err != nil {
			return fmt.Errorf("stage result: %w", err)
		}
	}
	return nil
}
