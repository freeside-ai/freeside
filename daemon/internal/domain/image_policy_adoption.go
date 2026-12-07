package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var (
	ErrImagePolicyAdoptionInvalid      = errors.New("image policy adoption is invalid")
	ErrImagePolicyAdoptionInconsistent = errors.New("image policy adoption id does not match its content")
	ErrImagePolicyAdoptionUnbacked     = errors.New("image policy adoption card is not backed by its refusal record")
)

const imagePolicyAdoptionEncodingVersion = "freeside.image-policy-adoption/v1"

type ImagePolicyAdoption struct {
	ID                  Digest                 `json:"id"`
	RepositoryID        int64                  `json:"repository_id"`
	Repository          string                 `json:"repository"`
	ProjectID           ProjectID              `json:"project_id"`
	ProposalInstanceID  ProposalInstanceID     `json:"proposal_instance_id"`
	RefusalRecordID     Digest                 `json:"refusal_record_id"`
	RecipeDigest        *Digest                `json:"recipe_digest"`
	RegistryAuthorities []string               `json:"registry_authorities"`
	SwiftManifests      *SwiftManifestAdoption `json:"swift_manifests,omitempty"`
	RecordedAt          time.Time              `json:"recorded_at"`
}

type canonicalImagePolicyAdoption struct {
	Version             string                 `json:"version"`
	RepositoryID        int64                  `json:"repository_id"`
	Repository          string                 `json:"repository"`
	ProjectID           ProjectID              `json:"project_id"`
	ProposalInstanceID  ProposalInstanceID     `json:"proposal_instance_id"`
	RefusalRecordID     Digest                 `json:"refusal_record_id"`
	RecipeDigest        *Digest                `json:"recipe_digest"`
	RegistryAuthorities []string               `json:"registry_authorities"`
	SwiftManifests      *SwiftManifestAdoption `json:"swift_manifests,omitempty"`
}

func NewImagePolicyAdoption(
	card ProposalInstance, project Project, recordedAt time.Time,
) (ImagePolicyAdoption, error) {
	params := card.Proposal.AdoptionProposal
	if card.Proposal.Kind != EffectImagePolicyAdoption || params == nil {
		return ImagePolicyAdoption{}, fmt.Errorf("image policy adoption from %s card: %w",
			card.Proposal.Kind, ErrEffectProposalInconsistent)
	}
	if params.ProjectID != project.ID {
		return ImagePolicyAdoption{}, fmt.Errorf("image policy adoption card project %q, project %q: %w",
			params.ProjectID, project.ID, ErrImagePolicyAdoptionUnbacked)
	}
	var recipe *Digest
	if params.RecipeDigest != nil {
		digest := *params.RecipeDigest
		recipe = &digest
	}
	var swift *SwiftManifestAdoption
	if params.SwiftManifests != nil {
		manifests := *params.SwiftManifests
		swift = &manifests
	}
	adoption := ImagePolicyAdoption{
		RepositoryID: project.RepositoryID, Repository: project.Repo, ProjectID: project.ID,
		ProposalInstanceID: card.ID, RefusalRecordID: params.RefusalRecordID,
		RecipeDigest: recipe, RegistryAuthorities: slices.Clone(params.RegistryAuthorities),
		SwiftManifests: swift, RecordedAt: recordedAt,
	}
	id, err := adoption.ComputeID()
	if err != nil {
		return ImagePolicyAdoption{}, err
	}
	adoption.ID = id
	if err := adoption.Validate(); err != nil {
		return ImagePolicyAdoption{}, err
	}
	return adoption, nil
}

func (a ImagePolicyAdoption) ComputeID() (Digest, error) {
	body, err := json.Marshal(canonicalImagePolicyAdoption{
		Version:      imagePolicyAdoptionEncodingVersion,
		RepositoryID: a.RepositoryID, Repository: a.Repository, ProjectID: a.ProjectID,
		ProposalInstanceID: a.ProposalInstanceID, RefusalRecordID: a.RefusalRecordID,
		RecipeDigest: a.RecipeDigest, RegistryAuthorities: a.RegistryAuthorities,
		SwiftManifests: a.SwiftManifests,
	})
	if err != nil {
		return "", fmt.Errorf("image policy adoption id: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (a ImagePolicyAdoption) Parameters() ImagePolicyAdoptionParameters {
	return ImagePolicyAdoptionParameters{
		ProjectID: a.ProjectID, RefusalRecordID: a.RefusalRecordID,
		RecipeDigest: a.RecipeDigest, RegistryAuthorities: a.RegistryAuthorities,
		SwiftManifests: a.SwiftManifests,
	}
}

func (a ImagePolicyAdoption) Validate() error {
	if a.RepositoryID <= 0 {
		return fmt.Errorf("image policy adoption repository_id %d: %w", a.RepositoryID, ErrNonPositive)
	}
	if !projectRepositoryPattern.MatchString(a.Repository) || strings.Contains(a.Repository, "..") {
		return fmt.Errorf("image policy adoption repository %q: %w", a.Repository, ErrImagePolicyAdoptionInvalid)
	}
	if a.ProposalInstanceID == "" {
		return fmt.Errorf("image policy adoption proposal_instance_id: %w", ErrEmptyID)
	}
	if err := a.Parameters().Validate(); err != nil {
		return fmt.Errorf("image policy adoption: %w", errors.Join(err, ErrImagePolicyAdoptionInvalid))
	}
	if a.RecordedAt.IsZero() {
		return fmt.Errorf("image policy adoption recorded_at: %w", ErrMissingTimestamp)
	}
	if a.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("image policy adoption recorded_at: %w", ErrTimestampNotUTC)
	}
	if !contentaddr.Valid(string(a.ID)) {
		return fmt.Errorf("image policy adoption id %q: %w", a.ID, ErrImagePolicyAdoptionInvalid)
	}
	computed, err := a.ComputeID()
	if err != nil {
		return err
	}
	if a.ID != computed {
		return fmt.Errorf("image policy adoption %s, content resolves to %s: %w",
			a.ID, computed, ErrImagePolicyAdoptionInconsistent)
	}
	return nil
}

func GateImagePolicyAdoption(proposal EffectProposal, project Project, refusal ImageUpkeepRefusal) error {
	if proposal.Kind != EffectImagePolicyAdoption || proposal.AdoptionProposal == nil {
		return ErrEffectProposalInconsistent
	}
	if err := proposal.Validate(); err != nil {
		return err
	}
	if err := project.Validate(); err != nil {
		return err
	}
	if err := refusal.Validate(); err != nil {
		return err
	}
	params := proposal.AdoptionProposal
	unbacked := func(reason string) error {
		return fmt.Errorf("image policy adoption card %s: %s: %w", proposal.Digest, reason, ErrImagePolicyAdoptionUnbacked)
	}
	switch {
	case project.ID != params.ProjectID:
		return unbacked("project differs")
	case refusal.ID != params.RefusalRecordID:
		return unbacked("refusal record differs")
	case refusal.Class != ImageUpkeepRefusalPolicy && refusal.Class != ImageUpkeepRefusalSwiftPackageDelta:
		return unbacked("refusal is class " + string(refusal.Class))
	case refusal.RepositoryID != project.RepositoryID:
		return unbacked("refusal belongs to another repository")
	}
	if params.RecipeDigest != nil && !refusalNames(refusal, RebuildRefusalRecipeChanged) {
		return unbacked("recipe digest proposed without a recipe_changed refusal")
	}
	if len(params.RegistryAuthorities) > 0 &&
		!refusalNames(refusal, RebuildRefusalUndeclaredAuthority, RebuildRefusalNoRegistrySet) {
		return unbacked("registry hosts proposed without an undeclared_authority or no_registry_set refusal")
	}
	swiftRefusal := refusal.Class == ImageUpkeepRefusalSwiftPackageDelta
	if swiftRefusal != (params.SwiftManifests != nil) {
		return unbacked("swift manifests proposed for a " + string(refusal.Class) + " refusal")
	}
	if swiftRefusal && !refusalNames(refusal, RebuildRefusalSwiftDependencyChanged) {
		return unbacked("swift manifests proposed without a swift_dependency_changed refusal")
	}
	return nil
}

func refusalNames(refusal ImageUpkeepRefusal, clauses ...RebuildRefusal) bool {
	return slices.ContainsFunc(refusal.Findings, func(finding ImageUpkeepClauseFinding) bool {
		return slices.Contains(clauses, finding.Clause)
	})
}
