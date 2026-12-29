package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type ReviewSourceFailure struct {
	Class domain.ReviewFailureClass
	Err   error
	Usage []UsageMeasurement
}

func (e *ReviewSourceFailure) Error() string {
	return fmt.Sprintf("review source %s failure: %v", e.Class, e.Err)
}

func (e *ReviewSourceFailure) Unwrap() error { return e.Err }

func ClassifyReviewSourceFailure(err error) domain.ReviewFailureClass {
	var failure *ReviewSourceFailure
	if errors.As(err, &failure) && failure.Class != "" {
		return failure.Class
	}
	return domain.ReviewFailureContradiction
}

func ReviewSourceFailureUsage(err error) []UsageMeasurement {
	var failure *ReviewSourceFailure
	if errors.As(err, &failure) {
		return slices.Clone(failure.Usage)
	}
	return nil
}

type ReviewSource interface {
	RequestReview(ctx context.Context, id domain.InvocationID, req ReviewRequest) error
	Inspect(ctx context.Context, id domain.InvocationID) (Status, error)
	Poll(ctx context.Context, id domain.InvocationID) (ReviewResult, error)
	Verify(ctx context.Context, id domain.InvocationID, expectedBase, expectedHead string) error
}

type ReviewRequestAuthorityVerifier interface {
	VerifyRequestAuthority(
		ctx context.Context, id domain.InvocationID, expected domain.Digest,
	) error
}

type ReviewRequestSupersessionVerifier interface {
	VerifyReviewRequestSupersession(ctx context.Context, id domain.InvocationID, expected ReviewRequest) error
}

type ReviewRequest struct {
	RunID        domain.RunID                  `json:"run_id"`
	Round        int                           `json:"round"`
	Repo         string                        `json:"repo"`
	RepositoryID int64                         `json:"repository_id"`
	BaseRef      string                        `json:"base_ref"`
	BaseSHA      string                        `json:"base_sha"`
	HeadSHA      string                        `json:"head_sha"`
	Workspace    string                        `json:"workspace"`
	Verification ReviewVerificationEvidence    `json:"verification"`
	Instructions ReviewInstructionBinding      `json:"instructions"`
	Admission    domain.ReviewAdmission        `json:"admission"`
	Inputs       []domain.StageInputAttachment `json:"inputs,omitempty"`
	RequestedAt  time.Time                     `json:"requested_at"`
}

type ReviewVerificationEvidence struct {
	Outcome                domain.VerificationOutcome `json:"outcome"`
	RecipeDigest           domain.Digest              `json:"recipe_digest"`
	EvidenceSnapshotDigest domain.Digest              `json:"evidence_snapshot_digest"`
	ArtifactDigests        []domain.Digest            `json:"artifact_digests"`
}

func NewReviewVerificationEvidence(
	evidence ReviewVerificationEvidence,
) (ReviewVerificationEvidence, error) {
	evidence.ArtifactDigests = slices.Clone(evidence.ArtifactDigests)
	slices.Sort(evidence.ArtifactDigests)
	evidence.ArtifactDigests = slices.Compact(evidence.ArtifactDigests)
	if len(evidence.ArtifactDigests) == 0 {
		evidence.ArtifactDigests = nil
	}
	if err := evidence.Validate(); err != nil {
		return ReviewVerificationEvidence{}, err
	}
	return evidence, nil
}

func (e ReviewVerificationEvidence) Validate() error {
	if e.Outcome != domain.VerificationPassed {
		return fmt.Errorf("review verification outcome %q: %w", e.Outcome, domain.ErrInvalidOutcome)
	}
	for _, item := range []struct {
		name   string
		digest domain.Digest
	}{
		{"recipe_digest", e.RecipeDigest},
		{"evidence_snapshot_digest", e.EvidenceSnapshotDigest},
	} {
		if !contentaddr.Valid(string(item.digest)) {
			return fmt.Errorf("review verification %s %q: %w",
				item.name, item.digest, domain.ErrInvalidReviewCompletionEvidence)
		}
	}
	for i, digest := range e.ArtifactDigests {
		if !contentaddr.Valid(string(digest)) ||
			(i > 0 && digest <= e.ArtifactDigests[i-1]) {
			return fmt.Errorf("review verification artifact_digests[%d] %q: %w",
				i, digest, domain.ErrDigestsNotCanonical)
		}
	}
	return nil
}

func (r ReviewRequest) Validate() error {
	switch {
	case r.RunID == "" && r.Admission.Automation == nil:
		return fmt.Errorf("review request run_id: %w", domain.ErrEmptyID)
	case r.Round < 1:
		return fmt.Errorf("review request round %d: %w", r.Round, domain.ErrNonPositive)
	case r.Repo == "" || r.RepositoryID <= 0 || r.BaseRef == "" ||
		r.BaseSHA == "" || r.HeadSHA == "" || r.Workspace == "":
		return fmt.Errorf("review request candidate binding: %w", domain.ErrEmptyField)
	case r.RequestedAt.IsZero():
		return fmt.Errorf("review request requested_at: %w", domain.ErrMissingTimestamp)
	case r.RequestedAt.Location() != time.UTC:
		return fmt.Errorf("review request requested_at: %w", domain.ErrTimestampNotUTC)
	}
	if err := errors.Join(
		r.Verification.Validate(), r.Instructions.Validate(), validateReviewInputs(r.Inputs),
	); err != nil {
		return err
	}
	if err := r.Admission.Validate(); err != nil {
		return fmt.Errorf("review request admission: %w", err)
	}
	if r.Admission.RunID != r.RunID {
		return fmt.Errorf("review request admission names run %q: %w",
			r.Admission.RunID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func validateReviewInputs(inputs []domain.StageInputAttachment) error {
	list := make([]domain.TaskAttachment, len(inputs))
	for i, input := range inputs {
		if err := input.Validate(); err != nil {
			return fmt.Errorf("review request input %d: %w", i, err)
		}
		list[i] = domain.TaskAttachment{
			Digest: input.Digest, Name: input.Name, MediaType: input.MediaType,
			ClaimedMediaType: string(input.MediaType), SizeBytes: input.SizeBytes,
		}
	}
	if err := domain.ValidateTaskAttachments(list); err != nil {
		return fmt.Errorf("review request inputs: %w", err)
	}
	return nil
}

func (r ReviewRequest) AuthorityDigest() (domain.Digest, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(struct {
		Version      string                        `json:"version"`
		RunID        domain.RunID                  `json:"run_id"`
		Round        int                           `json:"round"`
		Repo         string                        `json:"repo"`
		RepositoryID int64                         `json:"repository_id"`
		BaseRef      string                        `json:"base_ref"`
		BaseSHA      string                        `json:"base_sha"`
		HeadSHA      string                        `json:"head_sha"`
		Workspace    string                        `json:"workspace"`
		Verification ReviewVerificationEvidence    `json:"verification"`
		Instructions ReviewInstructionBinding      `json:"instructions"`
		Admission    domain.ReviewAdmission        `json:"admission"`
		Inputs       []domain.StageInputAttachment `json:"inputs,omitempty"`
	}{
		Version: "review-request-authority-v4", RunID: r.RunID, Round: r.Round,
		Repo: r.Repo, RepositoryID: r.RepositoryID, BaseRef: r.BaseRef,
		BaseSHA: r.BaseSHA, HeadSHA: r.HeadSHA, Workspace: r.Workspace,
		Verification: r.Verification, Instructions: r.Instructions,
		Admission: r.Admission, Inputs: r.Inputs,
	})
	if err != nil {
		return "", err
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

type ReviewResult struct {
	InvocationID        domain.InvocationID    `json:"invocation_id"`
	BaseSHA             string                 `json:"base_sha"`
	HeadSHA             string                 `json:"head_sha"`
	Admission           domain.ReviewAdmission `json:"admission"`
	ConfigurationDigest domain.Digest          `json:"configuration_digest"`
	InstructionDigest   domain.Digest          `json:"instruction_digest"`
	CompletedAt         time.Time              `json:"completed_at"`
	CompletionEvidence  domain.Digest          `json:"completion_evidence"`
	Findings            []domain.Finding       `json:"findings"`
	Usage               []UsageMeasurement     `json:"usage"`
}

func (r ReviewResult) Validate() error {
	if r.InvocationID == "" {
		return fmt.Errorf("review result invocation_id: %w", domain.ErrEmptyID)
	}
	if r.HeadSHA == "" {
		return fmt.Errorf("review result head_sha: %w", domain.ErrEmptyField)
	}
	if r.BaseSHA == "" ||
		!contentaddr.Valid(string(r.ConfigurationDigest)) ||
		!contentaddr.Valid(string(r.InstructionDigest)) {
		return fmt.Errorf("review result provenance: %w", domain.ErrEmptyField)
	}
	if err := r.Admission.Validate(); err != nil {
		return fmt.Errorf("review result: %w", err)
	}
	if !contentaddr.Valid(string(r.CompletionEvidence)) {
		return fmt.Errorf("review result completion evidence %q: %w",
			r.CompletionEvidence, domain.ErrInvalidReviewCompletionEvidence)
	}
	if r.CompletedAt.IsZero() {
		return fmt.Errorf("review result completed_at: %w", domain.ErrMissingTimestamp)
	}
	if r.CompletedAt.Location() != time.UTC {
		return fmt.Errorf("review result completed_at: %w", domain.ErrTimestampNotUTC)
	}
	seen := make(map[domain.FindingID]struct{}, len(r.Findings))
	for i, f := range r.Findings {
		if err := f.ValidateForReview(r.Admission); err != nil {
			return fmt.Errorf("review result findings[%d]: %w", i, err)
		}
		if f.Source == "" || f.Message == "" {
			return fmt.Errorf("review result findings[%d] attribution: %w", i, domain.ErrEmptyField)
		}
		if !slices.Contains(domain.AllFindingSeverities, f.Severity) {
			return fmt.Errorf("review result findings[%d] severity %q: %w",
				i, f.Severity, domain.ErrInvalidFindingSeverity)
		}
		if _, duplicate := seen[f.ID]; duplicate {
			return fmt.Errorf("review result findings[%d] duplicates %q: %w",
				i, f.ID, domain.ErrFindingsNotCanonical)
		}
		seen[f.ID] = struct{}{}
	}
	for i, measurement := range r.Usage {
		if err := measurement.Validate(); err != nil {
			return fmt.Errorf("review result usage[%d]: %w", i, err)
		}
	}
	return nil
}
