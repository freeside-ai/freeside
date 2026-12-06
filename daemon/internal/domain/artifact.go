package domain

import "fmt"

type Provenance struct {
	ProducerClass            ProducerClass    `json:"producer_class"`
	ProducerInvocationID     InvocationID     `json:"producer_invocation_id"`
	HeadBinding              HeadBinding      `json:"head_binding"`
	SourceHeadSHA            string           `json:"source_head_sha,omitempty"`
	VerificationRecipeDigest *Digest          `json:"verification_recipe_digest"`
	SensitivityClass         SensitivityClass `json:"sensitivity_class"`
}

func (p Provenance) Validate() error {
	if !p.ProducerClass.valid() {
		return fmt.Errorf("provenance producer_class %q: %w", p.ProducerClass, ErrInvalidProducerClass)
	}
	if p.ProducerInvocationID == "" {
		return fmt.Errorf("provenance producer_invocation_id: %w", ErrEmptyID)
	}
	if !p.HeadBinding.valid() {
		return fmt.Errorf("provenance head_binding %q: %w", p.HeadBinding, ErrInvalidHeadBinding)
	}
	switch p.HeadBinding {
	case HeadBound:
		if p.SourceHeadSHA == "" {
			return fmt.Errorf("provenance source_head_sha: %w", ErrEmptyField)
		}
	case HeadIndependent:
		if p.SourceHeadSHA != "" {
			return fmt.Errorf("head-independent provenance carries source_head_sha %q: %w", p.SourceHeadSHA, ErrProvenanceInconsistent)
		}
	}
	if !p.SensitivityClass.valid() {
		return fmt.Errorf("provenance sensitivity_class %q: %w", p.SensitivityClass, ErrInvalidSensitivityClass)
	}
	if p.VerificationRecipeDigest != nil && *p.VerificationRecipeDigest == "" {
		return fmt.Errorf("provenance verification_recipe_digest: %w", ErrEmptyField)
	}
	if p.ProducerClass == ProducerAgent && p.VerificationRecipeDigest != nil {
		return fmt.Errorf("agent artifact with a recipe digest: %w", ErrProvenanceInconsistent)
	}
	return nil
}

func (p Provenance) clone() Provenance {
	p.VerificationRecipeDigest = clonePtr(p.VerificationRecipeDigest)
	return p
}

type Artifact struct {
	ID              ArtifactID       `json:"id"`
	Type            ArtifactKind     `json:"type"`
	Digest          Digest           `json:"digest"`
	Provenance      Provenance       `json:"provenance"`
	PublishEligible bool             `json:"publish_eligible"`
	Metadata        EvidenceMetadata `json:"metadata"`
}

func (a Artifact) Validate() error {
	if a.ID == "" {
		return fmt.Errorf("artifact id: %w", ErrEmptyID)
	}
	if !a.Type.valid() {
		return fmt.Errorf("artifact %s type %q: %w", a.ID, a.Type, ErrInvalidArtifactKind)
	}
	if a.Digest == "" {
		return fmt.Errorf("artifact %s digest: %w", a.ID, ErrEmptyField)
	}
	if err := a.Provenance.Validate(); err != nil {
		return err
	}
	if err := a.Metadata.Validate(); err != nil {
		return fmt.Errorf("artifact %s: %w", a.ID, err)
	}
	if a.Metadata.Source != EvidenceSourceRun {
		return fmt.Errorf("artifact %s metadata source %q: %w", a.ID, a.Metadata.Source, ErrEvidenceSourceMismatch)
	}
	if a.PublishEligible {
		switch a.Provenance.ProducerClass {
		case ProducerVerifier, ProducerDaemon:
			if a.Provenance.VerificationRecipeDigest == nil {
				return fmt.Errorf("artifact %s publish_eligible without a recipe: %w", a.ID, ErrPublishEligibleInconsistent)
			}
		case ProducerAgent:
			return fmt.Errorf("artifact %s: agent artifact cannot be publish_eligible: %w", a.ID, ErrPublishEligibleInconsistent)
		}
	}
	return nil
}

func ValidatePublishEligibility(a Artifact, approvedRecipes map[Digest]bool) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if a.PublishEligible != computePublishEligible(a.Provenance, approvedRecipes) {
		return fmt.Errorf("artifact %s: %w", a.ID, ErrPublishEligibleInconsistent)
	}
	return nil
}

func (a Artifact) clone() Artifact {
	a.Provenance = a.Provenance.clone()
	return a
}

func cloneArtifacts(in []Artifact) []Artifact {
	if in == nil {
		return nil
	}
	out := make([]Artifact, len(in))
	for i, a := range in {
		out[i] = a.clone()
	}
	return out
}

type ArtifactInput struct {
	ID         ArtifactID
	Type       ArtifactKind
	Digest     Digest
	Provenance Provenance
	Metadata   EvidenceMetadata
}

func NewArtifact(in ArtifactInput, approvedRecipes map[Digest]bool) (Artifact, error) {
	a := Artifact{
		ID:         in.ID,
		Type:       in.Type,
		Digest:     in.Digest,
		Provenance: in.Provenance.clone(),
		Metadata:   in.Metadata,
	}
	if err := a.Validate(); err != nil {
		return Artifact{}, err
	}
	a.PublishEligible = computePublishEligible(a.Provenance, approvedRecipes)
	return a, nil
}

func computePublishEligible(p Provenance, approvedRecipes map[Digest]bool) bool {
	switch p.ProducerClass {
	case ProducerVerifier, ProducerDaemon:
		return p.VerificationRecipeDigest != nil && approvedRecipes[*p.VerificationRecipeDigest]
	case ProducerAgent:
		return false
	}
	return false
}

func EligibleForEvidenceSnapshot(a Artifact, approvedRecipes map[Digest]bool) error {
	if err := a.Validate(); err != nil {
		return err
	}
	switch a.Provenance.ProducerClass {
	case ProducerVerifier, ProducerDaemon:
		if a.Provenance.VerificationRecipeDigest == nil || !approvedRecipes[*a.Provenance.VerificationRecipeDigest] {
			return fmt.Errorf("evidence artifact %s: %w", a.ID, ErrUnapprovedRecipe)
		}
		if a.PublishEligible != computePublishEligible(a.Provenance, approvedRecipes) {
			return fmt.Errorf("evidence artifact %s publish_eligible stale: %w", a.ID, ErrPublishEligibleInconsistent)
		}
		return nil
	case ProducerAgent:
		return fmt.Errorf("evidence artifact %s: %w", a.ID, ErrAgentArtifactInEvidence)
	}
	return fmt.Errorf("evidence artifact %s producer_class %q: %w", a.ID, a.Provenance.ProducerClass, ErrInvalidProducerClass)
}
