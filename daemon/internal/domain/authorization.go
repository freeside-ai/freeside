package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const authorizationEncodingVersion = "freeside-candidate-authorization/v2"

const reevaluationInvocationSeparator = "/reevaluation/"

func ReevaluationVerificationInvocationID(verification InvocationID, commandID string) InvocationID {
	return InvocationID(string(verification) + reevaluationInvocationSeparator + commandID)
}

func IsReevaluationVerificationInvocation(invocation InvocationID) bool {
	verification, commandID, ok := strings.Cut(string(invocation), reevaluationInvocationSeparator)
	return ok && verification != "" && commandID != ""
}

func (c CandidateFindingClass) Waivable() bool {
	switch c {
	case FindingClassControlPlane, FindingClassImportIntegrity, FindingClassSecret:
		return false
	case FindingClassRepoChangePolicy:
		return true
	}
	return false
}

type WaiverRecord struct {
	DecisionID     string    `json:"decision_id"`
	DecidedBy      Author    `json:"decided_by"`
	DecidedAt      time.Time `json:"decided_at"`
	Justification  string    `json:"justification"`
	DecisionDigest Digest    `json:"decision_digest"`
}

func (w WaiverRecord) Validate() error {
	if w.DecisionID == "" {
		return fmt.Errorf("waiver decision_id: %w", ErrEmptyID)
	}
	if !w.DecidedBy.valid() {
		return fmt.Errorf("waiver %s decided_by %q: %w", w.DecisionID, w.DecidedBy, ErrInvalidAuthor)
	}
	if w.DecidedBy == AuthorAgent {
		return fmt.Errorf("waiver %s: %w", w.DecisionID, ErrAgentWaiver)
	}
	if w.DecidedAt.IsZero() {
		return fmt.Errorf("waiver %s decided_at: %w", w.DecisionID, ErrMissingTimestamp)
	}
	if w.DecidedAt.Location() != time.UTC {
		return fmt.Errorf("waiver %s decided_at: %w", w.DecisionID, ErrTimestampNotUTC)
	}
	if w.Justification == "" {
		return fmt.Errorf("waiver %s justification: %w", w.DecisionID, ErrEmptyField)
	}
	if w.DecisionDigest == "" {
		return fmt.Errorf("waiver %s decision_digest: %w", w.DecisionID, ErrEmptyField)
	}
	return nil
}

type CandidateFinding struct {
	Class       CandidateFindingClass  `json:"class"`
	Category    *ControlPlaneCategory  `json:"category"`
	Origin      CandidateFindingOrigin `json:"origin"`
	Kind        string                 `json:"kind"`
	Path        string                 `json:"path,omitempty"`
	PathHex     string                 `json:"path_hex,omitempty"`
	Detail      string                 `json:"detail,omitempty"`
	Disposition FindingDisposition     `json:"disposition"`
	Waiver      *WaiverRecord          `json:"waiver"`
}

func (f CandidateFinding) Validate() error {
	if !f.Class.valid() {
		return fmt.Errorf("finding class %q: %w", f.Class, ErrInvalidFindingClass)
	}
	switch f.Class {
	case FindingClassControlPlane:
		if f.Category == nil {
			return fmt.Errorf("control-plane finding %q category: %w", f.Kind, ErrCategoryInconsistent)
		}
		if !f.Category.valid() {
			return fmt.Errorf("finding %q category %q: %w", f.Kind, *f.Category, ErrInvalidFindingCategory)
		}
	case FindingClassImportIntegrity, FindingClassRepoChangePolicy, FindingClassSecret:
		if f.Category != nil {
			return fmt.Errorf("%s finding %q carries a control-plane category: %w", f.Class, f.Kind, ErrCategoryInconsistent)
		}
	}
	if !f.Origin.valid() {
		return fmt.Errorf("finding %q origin %q: %w", f.Kind, f.Origin, ErrInvalidFindingOrigin)
	}
	if f.Kind == "" {
		return fmt.Errorf("finding kind: %w", ErrEmptyField)
	}
	if f.Path != "" && f.PathHex != "" {
		return fmt.Errorf("finding %q: %w", f.Kind, ErrFindingPathConflict)
	}
	if !f.Disposition.valid() {
		return fmt.Errorf("finding %q disposition %q: %w", f.Kind, f.Disposition, ErrInvalidFindingDisposition)
	}
	switch f.Disposition {
	case DispositionWaived:
		if !f.Class.Waivable() {
			return fmt.Errorf("finding %q class %s: %w", f.Kind, f.Class, ErrNonWaivableFinding)
		}
		if f.Waiver == nil {
			return fmt.Errorf("waived finding %q: %w", f.Kind, ErrWaiverInconsistent)
		}
		if err := f.Waiver.Validate(); err != nil {
			return fmt.Errorf("finding %q: %w", f.Kind, err)
		}
	case DispositionBlocking:
		if f.Waiver != nil {
			return fmt.Errorf("blocking finding %q carries a waiver: %w", f.Kind, ErrWaiverInconsistent)
		}
	case DispositionAdvisory:
		if f.Class != FindingClassControlPlane || !f.Category.AdvisoryUnder(AutomationChangesAdvisory) {
			return fmt.Errorf("advisory finding %q class %s: %w", f.Kind, f.Class, ErrNonAdvisoryFinding)
		}
		if f.Waiver != nil {
			return fmt.Errorf("advisory finding %q carries a waiver: %w", f.Kind, ErrWaiverInconsistent)
		}
	}
	return nil
}

func (a CandidateAuthorization) ValidateAdvisoryStance(policy AutomationChangePolicy) error {
	for _, f := range a.Findings {
		if f.Disposition != DispositionAdvisory {
			continue
		}
		if f.Category == nil || !f.Category.AdvisoryUnder(policy) {
			return fmt.Errorf("advisory finding %q under stance %q: %w", f.Kind, policy, ErrNonAdvisoryFinding)
		}
	}
	return nil
}

func (f CandidateFinding) clone() CandidateFinding {
	f.Category = clonePtr(f.Category)
	f.Waiver = clonePtr(f.Waiver)
	return f
}

type CandidateAuthorization struct {
	ID                       Digest              `json:"id"`
	Repo                     string              `json:"repo"`
	BaseSHA                  string              `json:"base_sha"`
	HeadSHA                  string              `json:"head_sha"`
	ImportResultDigest       Digest              `json:"import_result_digest"`
	VerificationRecipeDigest Digest              `json:"verification_recipe_digest"`
	EvidenceSnapshotDigest   Digest              `json:"evidence_snapshot_digest"`
	VerificationOutcome      VerificationOutcome `json:"verification_outcome"`
	Findings                 []CandidateFinding  `json:"findings"`
	TrustProfileDigest       Digest              `json:"trust_profile_digest"`
	InvocationID             InvocationID        `json:"invocation_id"`
	CreatedAt                time.Time           `json:"created_at"`
	AuthorizesPublication    bool                `json:"authorizes_publication"`
}

type CandidateAuthorizationInput struct {
	Repo                     string
	BaseSHA                  string
	HeadSHA                  string
	ImportResultDigest       Digest
	VerificationRecipeDigest Digest
	EvidenceSnapshotDigest   Digest
	VerificationOutcome      VerificationOutcome
	Findings                 []CandidateFinding
	TrustProfileDigest       Digest
	InvocationID             InvocationID
	CreatedAt                time.Time
}

func ComputeEvidenceSnapshotDigest(artifacts []Artifact) (Digest, error) {
	payload, err := json.Marshal(artifacts)
	if err != nil {
		return "", fmt.Errorf("encode evidence snapshot: %w", err)
	}
	sum := sha256.Sum256(payload)
	return Digest(contentaddr.Format(sum[:])), nil
}

func NewCandidateAuthorization(in CandidateAuthorizationInput) (CandidateAuthorization, error) {
	findings, err := canonicalFindings(in.Findings)
	if err != nil {
		return CandidateAuthorization{}, err
	}
	a := CandidateAuthorization{
		Repo:                     in.Repo,
		BaseSHA:                  in.BaseSHA,
		HeadSHA:                  in.HeadSHA,
		ImportResultDigest:       in.ImportResultDigest,
		VerificationRecipeDigest: in.VerificationRecipeDigest,
		EvidenceSnapshotDigest:   in.EvidenceSnapshotDigest,
		VerificationOutcome:      in.VerificationOutcome,
		Findings:                 findings,
		TrustProfileDigest:       in.TrustProfileDigest,
		InvocationID:             in.InvocationID,
		CreatedAt:                in.CreatedAt.UTC(),
	}
	id, err := a.ComputeID()
	if err != nil {
		return CandidateAuthorization{}, err
	}
	a.ID = id
	a.AuthorizesPublication = computeAuthorizesPublication(a.VerificationOutcome, a.Findings)
	if err := a.Validate(); err != nil {
		return CandidateAuthorization{}, err
	}
	return a, nil
}

func canonicalFindings(in []CandidateFinding) ([]CandidateFinding, error) {
	if len(in) == 0 {
		return nil, nil
	}
	type encoded struct {
		finding  CandidateFinding
		encoding []byte
	}
	sorted := make([]encoded, len(in))
	for i, f := range in {
		clone := f.clone()
		enc, err := json.Marshal(clone)
		if err != nil {
			return nil, fmt.Errorf("candidate finding %q: %w", f.Kind, err)
		}
		sorted[i] = encoded{finding: clone, encoding: enc}
	}
	slices.SortStableFunc(sorted, func(a, b encoded) int {
		return bytes.Compare(a.encoding, b.encoding)
	})
	out := make([]CandidateFinding, len(sorted))
	for i, e := range sorted {
		out[i] = e.finding
	}
	return out, nil
}

type canonicalAuthorization struct {
	Version                  string              `json:"version"`
	Repo                     string              `json:"repo"`
	BaseSHA                  string              `json:"base_sha"`
	HeadSHA                  string              `json:"head_sha"`
	ImportResultDigest       Digest              `json:"import_result_digest"`
	VerificationRecipeDigest Digest              `json:"verification_recipe_digest"`
	EvidenceSnapshotDigest   Digest              `json:"evidence_snapshot_digest"`
	VerificationOutcome      VerificationOutcome `json:"verification_outcome"`
	Findings                 []CandidateFinding  `json:"findings"`
	TrustProfileDigest       Digest              `json:"trust_profile_digest"`
	InvocationID             InvocationID        `json:"invocation_id"`
	CreatedAt                time.Time           `json:"created_at"`
}

func (a CandidateAuthorization) ComputeID() (Digest, error) {
	findings, err := canonicalFindings(a.Findings)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonicalAuthorization{
		Version:                  authorizationEncodingVersion,
		Repo:                     a.Repo,
		BaseSHA:                  a.BaseSHA,
		HeadSHA:                  a.HeadSHA,
		ImportResultDigest:       a.ImportResultDigest,
		VerificationRecipeDigest: a.VerificationRecipeDigest,
		EvidenceSnapshotDigest:   a.EvidenceSnapshotDigest,
		VerificationOutcome:      a.VerificationOutcome,
		Findings:                 findings,
		TrustProfileDigest:       a.TrustProfileDigest,
		InvocationID:             a.InvocationID,
		CreatedAt:                a.CreatedAt,
	})
	if err != nil {
		return "", fmt.Errorf("candidate authorization id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func computeAuthorizesPublication(outcome VerificationOutcome, findings []CandidateFinding) bool {
	switch outcome {
	case VerificationFailed:
		return false
	case VerificationPassed:
		for _, f := range findings {
			if findingBlocks(f.Disposition) {
				return false
			}
		}
		return true
	}
	return false
}

func findingBlocks(d FindingDisposition) bool {
	switch d {
	case DispositionBlocking:
		return true
	case DispositionWaived, DispositionAdvisory:
		return false
	}
	return true
}

func (a CandidateAuthorization) Validate() error {
	if a.Repo == "" {
		return fmt.Errorf("authorization repo: %w", ErrEmptyField)
	}
	if a.BaseSHA == "" {
		return fmt.Errorf("authorization base_sha: %w", ErrEmptyField)
	}
	if a.HeadSHA == "" {
		return fmt.Errorf("authorization head_sha: %w", ErrEmptyField)
	}
	if a.ImportResultDigest == "" {
		return fmt.Errorf("authorization import_result_digest: %w", ErrEmptyField)
	}
	if a.VerificationRecipeDigest == "" {
		return fmt.Errorf("authorization verification_recipe_digest: %w", ErrEmptyField)
	}
	if a.EvidenceSnapshotDigest == "" {
		return fmt.Errorf("authorization evidence_snapshot_digest: %w", ErrEmptyField)
	}
	if !a.VerificationOutcome.valid() {
		return fmt.Errorf("authorization verification_outcome %q: %w", a.VerificationOutcome, ErrInvalidOutcome)
	}
	if a.TrustProfileDigest == "" {
		return fmt.Errorf("authorization trust_profile_digest: %w", ErrEmptyField)
	}
	if a.InvocationID == "" {
		return fmt.Errorf("authorization invocation_id: %w", ErrEmptyID)
	}
	if a.CreatedAt.IsZero() {
		return fmt.Errorf("authorization created_at: %w", ErrMissingTimestamp)
	}
	if a.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("authorization created_at: %w", ErrTimestampNotUTC)
	}
	if a.Findings != nil && len(a.Findings) == 0 {
		return fmt.Errorf("authorization findings: empty list must be nil: %w", ErrFindingsNotCanonical)
	}
	var prev []byte
	for i := range a.Findings {
		f := a.Findings[i]
		if err := f.Validate(); err != nil {
			return err
		}
		enc, err := json.Marshal(f)
		if err != nil {
			return fmt.Errorf("authorization finding %q: %w", f.Kind, err)
		}
		if i > 0 {
			switch bytes.Compare(prev, enc) {
			case 0:
				return fmt.Errorf("authorization finding %q: %w", f.Kind, ErrDuplicate)
			case 1:
				return fmt.Errorf("authorization finding %q: %w", f.Kind, ErrFindingsNotCanonical)
			}
		}
		prev = enc
	}
	if a.ID == "" {
		return fmt.Errorf("authorization id: %w", ErrEmptyID)
	}
	computed, err := a.ComputeID()
	if err != nil {
		return err
	}
	if a.ID != computed {
		return fmt.Errorf("authorization %s id, content resolves to %s: %w", a.ID, computed, ErrAuthorizationInconsistent)
	}
	if a.AuthorizesPublication != computeAuthorizesPublication(a.VerificationOutcome, a.Findings) {
		return fmt.Errorf("authorization %s authorizes_publication: %w", a.ID, ErrAuthorizationInconsistent)
	}
	return nil
}
