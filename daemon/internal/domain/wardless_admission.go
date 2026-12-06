package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type InterimCallLaunchAudit struct {
	AdapterDigest Digest `json:"adapter_digest"`
	HarnessBuild  string `json:"harness_build"`
	AuditedOn     string `json:"audited_on"`
}

func (a InterimCallLaunchAudit) Validate() error {
	if !contentaddr.Valid(string(a.AdapterDigest)) {
		return fmt.Errorf("interim call launch audit adapter_digest %q: %w", a.AdapterDigest, ErrInvalidDigest)
	}
	if a.HarnessBuild == "" {
		return fmt.Errorf("interim call launch audit harness_build: %w", ErrEmptyField)
	}
	if _, err := time.Parse(time.DateOnly, a.AuditedOn); err != nil {
		return fmt.Errorf("interim call launch audit audited_on %q: %w", a.AuditedOn, ErrMissingTimestamp)
	}
	return nil
}

type WardlessAdmissionInput struct {
	Role           RoleName
	Line           LineupSelection
	LineupRevision Digest
	Selection      AgentSelection
	Route          RouteFragment
	Adapter        AdapterFragment
	PromptDigest   Digest
	Enrollment     ClientEnrollment
	Generation     EnrollmentGeneration
	Deadline       time.Time
	ExpiryMargin   time.Duration
	LaunchProof    *InterimCallLaunchAudit
}

type WardlessAdmission struct {
	Role                 RoleName               `json:"role"`
	AgentDigest          Digest                 `json:"agent_digest"`
	PromptDigest         Digest                 `json:"prompt_digest"`
	LineupRevision       Digest                 `json:"lineup_revision"`
	EnrollmentID         ClientEnrollmentID     `json:"enrollment_id"`
	EnrollmentGeneration int                    `json:"enrollment_generation"`
	InterimLaunchAudit   InterimCallLaunchAudit `json:"interim_launch_audit"`
}

func (a WardlessAdmission) Validate() error {
	if !a.Role.valid() {
		return fmt.Errorf("wardless admission role %q: %w", a.Role, ErrInvalidRoleName)
	}
	if a.Role.LaunchShape() != LaunchShapeWardless {
		return fmt.Errorf("wardless admission role %q: %w", a.Role, ErrRoleNotWardless)
	}
	for field, digest := range map[string]Digest{
		"agent_digest": a.AgentDigest, "prompt_digest": a.PromptDigest,
		"lineup_revision": a.LineupRevision,
	} {
		if !contentaddr.Valid(string(digest)) {
			return fmt.Errorf("wardless admission %s %s %q: %w", a.Role, field, digest, ErrInvalidDigest)
		}
	}
	if a.EnrollmentID == "" {
		return fmt.Errorf("wardless admission %s enrollment_id: %w", a.Role, ErrEmptyID)
	}
	if a.EnrollmentGeneration < 1 {
		return fmt.Errorf("wardless admission %s enrollment_generation %d: %w",
			a.Role, a.EnrollmentGeneration, ErrNonPositive)
	}
	if err := a.InterimLaunchAudit.Validate(); err != nil {
		return fmt.Errorf("wardless admission %s: %w", a.Role, err)
	}
	return nil
}

func AdmitWardlessRole(in WardlessAdmissionInput) (WardlessAdmission, error) {
	if !in.Role.valid() {
		return WardlessAdmission{}, fmt.Errorf("wardless admission role %q: %w", in.Role, ErrInvalidRoleName)
	}
	if in.Role.LaunchShape() != LaunchShapeWardless {
		return WardlessAdmission{}, fmt.Errorf("wardless admission role %q: %w", in.Role, ErrRoleNotWardless)
	}
	fail := func(sentinel error, format string, args ...any) (WardlessAdmission, error) {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %s: %w",
			in.Role, fmt.Sprintf(format, args...), sentinel)
	}

	if !contentaddr.Valid(string(in.LineupRevision)) {
		return fail(ErrInvalidDigest, "lineup_revision %q", in.LineupRevision)
	}
	if err := in.Selection.Validate(); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}
	if err := in.Route.Validate(); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}
	if err := in.Adapter.Validate(); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}
	if in.Selection.AdapterDigest != in.Adapter.Digest {
		return fail(ErrAdmissionDerivationMismatch,
			"selection pins adapter %s, closure supplies %s", in.Selection.AdapterDigest, in.Adapter.Digest)
	}
	if !sendsEffort(in.Adapter, in.Selection.Effort) {
		return fail(ErrAgentJoinInvalid, "effort %q is not sendable by the selection's adapter", in.Selection.Effort)
	}
	if !contentaddr.Valid(string(in.PromptDigest)) {
		return fail(ErrInvalidDigest, "prompt digest %q", in.PromptDigest)
	}

	if in.Line.TaskLineSelection() != (TaskLineSelection{
		EnrollmentID: in.Selection.EnrollmentID, ModelID: in.Selection.ModelID, Effort: in.Selection.Effort,
	}) {
		return fail(ErrLineupSelectionMismatch, "line names %s, the selection is %s/%s/%s",
			in.Line.TaskLineSelection().Text(),
			in.Selection.EnrollmentID, in.Selection.ModelID, in.Selection.Effort)
	}
	if in.Line.PromptDigest != in.PromptDigest {
		return fail(ErrLineupSelectionMismatch,
			"line names prompt %s, revision resolves %s", in.Line.PromptDigest, in.PromptDigest)
	}

	if in.LaunchProof == nil {
		return fail(ErrCallLaunchUnproved, "no launch proof for adapter %s", in.Adapter.Digest)
	}
	proof := *in.LaunchProof
	if err := proof.Validate(); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}
	if in.Adapter.ClientKind != HarnessClientClaudeCode {
		return fail(ErrCallLaunchUnproved,
			"a hand audit admits only the claude_code call driver, adapter drives %q", in.Adapter.ClientKind)
	}
	if proof.AdapterDigest != in.Adapter.Digest {
		return fail(ErrCallLaunchUnproved,
			"audit covers adapter %s, selection runs %s", proof.AdapterDigest, in.Adapter.Digest)
	}
	if proof.HarnessBuild != in.Adapter.HarnessBuild {
		return fail(ErrCallLaunchUnproved,
			"audit covers harness build %q, adapter pins %q", proof.HarnessBuild, in.Adapter.HarnessBuild)
	}

	if err := in.Enrollment.Validate(); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}
	if err := in.Generation.Validate(); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}
	if in.Selection.EnrollmentID != in.Enrollment.ID {
		return fail(ErrAdmissionDerivationMismatch,
			"selection names enrollment %s, closure supplies %s", in.Selection.EnrollmentID, in.Enrollment.ID)
	}
	if in.Enrollment.HarnessClient != in.Adapter.ClientKind {
		return fail(ErrAdmissionDerivationMismatch,
			"enrollment binds client %q, adapter drives %q", in.Enrollment.HarnessClient, in.Adapter.ClientKind)
	}
	if in.Generation.Ordinal < 1 {
		return fail(ErrNonPositive, "enrollment generation ordinal %d is not a persisted generation", in.Generation.Ordinal)
	}
	if err := ValidateGenerationExpiryMargin(in.Enrollment, in.Generation, in.Deadline, in.ExpiryMargin); err != nil {
		return WardlessAdmission{}, fmt.Errorf("wardless admission %s: %w", in.Role, err)
	}

	admission := WardlessAdmission{
		Role: in.Role, AgentDigest: in.Selection.Digest, PromptDigest: in.PromptDigest,
		LineupRevision: in.LineupRevision,
		EnrollmentID:   in.Enrollment.ID, EnrollmentGeneration: in.Generation.Ordinal,
		InterimLaunchAudit: proof,
	}
	if err := admission.Validate(); err != nil {
		return WardlessAdmission{}, err
	}
	return admission, nil
}
