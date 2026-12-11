package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordImagePolicyAdoptionSQL = `
INSERT INTO image_policy_adoptions (id, repository_id, instance_id, refusal_id, recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING`
	listImagePolicyAdoptionsSQL = `
SELECT id, repository_id, instance_id, refusal_id, recorded_at, body
FROM image_policy_adoptions ORDER BY recorded_at, id`
	imagePolicyAdoptionForInstanceSQL = `
SELECT id, repository_id, instance_id, refusal_id, recorded_at, body
FROM image_policy_adoptions WHERE instance_id = ?`
)

func (tx *WriteTx) RecordImagePolicyAdoption(
	ctx context.Context, instanceID domain.ProposalInstanceID, recordedAt time.Time,
) (domain.ImagePolicyAdoption, error) {
	card, project, err := tx.approvedAdoptionCard(ctx, instanceID)
	if err != nil {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("record image policy adoption %q: %w", instanceID, err)
	}
	adoption, err := domain.NewImagePolicyAdoption(card, project, recordedAt.UTC())
	if err != nil {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("record image policy adoption %q: %w", instanceID, err)
	}
	body, err := encode(adoption)
	if err != nil {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("record image policy adoption %q: %w", instanceID, err)
	}
	tx.adoptions = nil
	if _, err := tx.tx.ExecContext(ctx, recordImagePolicyAdoptionSQL,
		adoption.ID, adoption.RepositoryID, adoption.ProposalInstanceID, adoption.RefusalRecordID,
		formatTime(adoption.RecordedAt), body,
	); err != nil {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("record image policy adoption %q: %w", instanceID, err)
	}
	stored, found, err := tx.ImagePolicyAdoptionForInstance(ctx, instanceID)
	if err != nil {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("record image policy adoption %q: %w", instanceID, err)
	}
	if !found {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("record image policy adoption %q: %w", instanceID, errRowInconsistent)
	}
	return stored, nil
}

func (tx *ReadTx) approvedAdoptionCard(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) (domain.ProposalInstance, domain.Project, error) {
	card, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return domain.ProposalInstance{}, domain.Project{}, err
	}
	if card.Proposal.Kind != domain.EffectImagePolicyAdoption || card.Proposal.AdoptionProposal == nil {
		return domain.ProposalInstance{}, domain.Project{}, fmt.Errorf("instance is a %s card: %w",
			card.Proposal.Kind, domain.ErrEffectProposalInconsistent)
	}
	decision, err := tx.ProposalDecisionForInstance(ctx, instanceID)
	if err != nil {
		return domain.ProposalInstance{}, domain.Project{}, err
	}
	if decision == nil || decision.Action != domain.ActionApprove {
		return domain.ProposalInstance{}, domain.Project{}, fmt.Errorf("card is not approved: %w",
			domain.ErrTransitionCommandMismatch)
	}
	command, err := tx.GetCommand(ctx, decision.CommandID)
	if err != nil {
		return domain.ProposalInstance{}, domain.Project{}, err
	}
	item, err := tx.GetAttentionItemRecord(ctx, command.ItemID)
	if err != nil {
		return domain.ProposalInstance{}, domain.Project{}, err
	}
	if item.ProjectID != card.Proposal.AdoptionProposal.ProjectID ||
		item.Subject.Type != domain.SubjectProposalBatch ||
		item.Subject.ID != domain.SubjectID(card.ProposalBatchID) ||
		!slices.Equal(item.ArtifactDigests, []domain.Digest{card.Proposal.Digest}) ||
		decision.SelectedDigest == nil || *decision.SelectedDigest != card.Proposal.Digest {
		return domain.ProposalInstance{}, domain.Project{}, fmt.Errorf("card is not approved through its own item: %w",
			domain.ErrTransitionCommandMismatch)
	}
	project, err := tx.GetProject(ctx, card.Proposal.AdoptionProposal.ProjectID)
	if err != nil {
		return domain.ProposalInstance{}, domain.Project{}, err
	}
	return card, project, nil
}

func (tx *ReadTx) ImagePolicyAdoptionForInstance(
	ctx context.Context, instanceID domain.ProposalInstanceID,
) (domain.ImagePolicyAdoption, bool, error) {
	adoption, err := scanImagePolicyAdoption(tx.tx.QueryRowContext(ctx, imagePolicyAdoptionForInstanceSQL, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ImagePolicyAdoption{}, false, nil
	}
	if err != nil {
		return domain.ImagePolicyAdoption{}, false, fmt.Errorf("image policy adoption for %q: %w", instanceID, err)
	}
	if adoption.ProposalInstanceID != instanceID {
		return domain.ImagePolicyAdoption{}, false, fmt.Errorf("image policy adoption for %q: %w", instanceID, errRowInconsistent)
	}
	if err := tx.gateImagePolicyAdoption(ctx, adoption); err != nil {
		return domain.ImagePolicyAdoption{}, false, fmt.Errorf("image policy adoption for %q: %w", instanceID, err)
	}
	return adoption, true, nil
}

func (tx *ReadTx) ListImagePolicyAdoptions(
	ctx context.Context, repositoryID int64,
) ([]domain.ImagePolicyAdoption, error) {
	adoptions, err := tx.imagePolicyAdoptions(ctx)
	if err != nil {
		return nil, err
	}
	var out []domain.ImagePolicyAdoption
	for _, adoption := range adoptions {
		if adoption.RepositoryID == repositoryID {
			out = append(out, adoption)
		}
	}
	return out, nil
}

func (tx *ReadTx) EffectiveApprovedRecipes(ctx context.Context, repositoryID int64) (map[domain.Digest]bool, error) {
	adoptions, err := tx.imagePolicyAdoptions(ctx)
	if err != nil {
		return nil, err
	}
	return tx.recipesWith(ctx, adoptions, func(a domain.ImagePolicyAdoption) bool {
		return a.RepositoryID == repositoryID
	})
}

func (tx *ReadTx) AdoptedRegistryHosts(ctx context.Context, repositoryID int64) ([]string, error) {
	adoptions, err := tx.ListImagePolicyAdoptions(ctx, repositoryID)
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, adoption := range adoptions {
		hosts = append(hosts, adoption.RegistryAuthorities...)
	}
	slices.Sort(hosts)
	return slices.Compact(hosts), nil
}

func (tx *ReadTx) AdoptedSwiftManifests(
	ctx context.Context, repositoryID int64,
) ([]domain.SwiftManifestAdoption, error) {
	adoptions, err := tx.ListImagePolicyAdoptions(ctx, repositoryID)
	if err != nil {
		return nil, err
	}
	var manifests []domain.SwiftManifestAdoption
	for _, adoption := range adoptions {
		if adoption.SwiftManifests != nil {
			manifests = append(manifests, *adoption.SwiftManifests)
		}
	}
	return manifests, nil
}

func (tx *ReadTx) storeRecipeSet(ctx context.Context) (map[domain.Digest]bool, error) {
	adoptions, err := tx.imagePolicyAdoptions(ctx)
	if err != nil {
		return nil, err
	}
	if len(adoptions) == 0 {
		return tx.recipeBase(ctx)
	}
	return tx.recipesWith(ctx, adoptions, func(domain.ImagePolicyAdoption) bool { return true })
}

func (tx *ReadTx) recipeBase(ctx context.Context) (map[domain.Digest]bool, error) {
	if tx.baseRecipes != nil {
		return tx.baseRecipes, nil
	}
	projects, err := tx.storedProjectRecipes(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the stored projects' recipes: %w", err)
	}
	recipes := maps.Clone(tx.approvedRecipes)
	if recipes == nil {
		recipes = map[domain.Digest]bool{}
	}
	for recipe := range projects {
		if tx.recipeScope == nil || tx.recipeScope[recipe] {
			recipes[recipe] = true
		}
	}
	defaultBranch, err := tx.servedDefaultBranchRecipes(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the default-branch recipes: %w", err)
	}
	for recipe := range defaultBranch {
		if tx.recipeScope == nil || tx.recipeScope[recipe] {
			recipes[recipe] = true
		}
	}
	tx.baseRecipes = recipes
	return recipes, nil
}

func (tx *ReadTx) recipesWith(
	ctx context.Context, adoptions []domain.ImagePolicyAdoption, selected func(domain.ImagePolicyAdoption) bool,
) (map[domain.Digest]bool, error) {
	base, err := tx.recipeBase(ctx)
	if err != nil {
		return nil, err
	}
	recipes := maps.Clone(base)
	for _, adoption := range adoptions {
		if adoption.RecipeDigest == nil || !selected(adoption) {
			continue
		}
		if tx.recipeScope != nil && !tx.recipeScope[*adoption.RecipeDigest] {
			continue
		}
		recipes[*adoption.RecipeDigest] = true
	}
	return recipes, nil
}

func (tx *ReadTx) imagePolicyAdoptions(ctx context.Context) ([]domain.ImagePolicyAdoption, error) {
	if tx.adoptions != nil {
		return *tx.adoptions, nil
	}
	exists, err := tx.tableExists(ctx, "image_policy_adoptions")
	if err != nil {
		return nil, fmt.Errorf("list image policy adoptions: %w", err)
	}
	var adoptions []domain.ImagePolicyAdoption
	if exists {
		adoptions, err = tx.scanImagePolicyAdoptions(ctx)
		if err != nil {
			return nil, fmt.Errorf("list image policy adoptions: %w", err)
		}
	}
	for _, adoption := range adoptions {
		if err := tx.gateImagePolicyAdoption(ctx, adoption); err != nil {
			return nil, fmt.Errorf("image policy adoption %s: %w", adoption.ID, err)
		}
	}
	tx.adoptions = &adoptions
	return adoptions, nil
}

func (tx *ReadTx) scanImagePolicyAdoptions(ctx context.Context) ([]domain.ImagePolicyAdoption, error) {
	rows, err := tx.tx.QueryContext(ctx, listImagePolicyAdoptionsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports deferred-close failures
	var adoptions []domain.ImagePolicyAdoption
	for rows.Next() {
		adoption, err := scanImagePolicyAdoption(rows)
		if err != nil {
			return nil, err
		}
		adoptions = append(adoptions, adoption)
	}
	return adoptions, rows.Err()
}

func (tx *ReadTx) gateImagePolicyAdoption(ctx context.Context, adoption domain.ImagePolicyAdoption) error {
	card, project, err := tx.approvedAdoptionCard(ctx, adoption.ProposalInstanceID)
	if err != nil {
		return err
	}
	params, recorded := card.Proposal.AdoptionProposal, adoption.Parameters()
	if params.ProjectID != recorded.ProjectID || params.RefusalRecordID != recorded.RefusalRecordID ||
		!optionalDigestEqual(params.RecipeDigest, recorded.RecipeDigest) ||
		!slices.Equal(params.RegistryAuthorities, recorded.RegistryAuthorities) ||
		!optionalSwiftManifestsEqual(params.SwiftManifests, recorded.SwiftManifests) ||
		project.RepositoryID != adoption.RepositoryID {
		return errRowInconsistent
	}
	return nil
}

func optionalDigestEqual(a, b *domain.Digest) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func optionalSwiftManifestsEqual(a, b *domain.SwiftManifestAdoption) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func scanImagePolicyAdoption(row scanner) (domain.ImagePolicyAdoption, error) {
	var (
		id, instanceID, refusalID, recordedAt string
		repositoryID                          int64
		body                                  []byte
	)
	if err := row.Scan(&id, &repositoryID, &instanceID, &refusalID, &recordedAt, &body); err != nil {
		return domain.ImagePolicyAdoption{}, err
	}
	adoption, err := decode[domain.ImagePolicyAdoption](body)
	if err != nil {
		return domain.ImagePolicyAdoption{}, fmt.Errorf("%w: %w", errRowInconsistent, err)
	}
	if string(adoption.ID) != id || adoption.RepositoryID != repositoryID ||
		string(adoption.ProposalInstanceID) != instanceID || string(adoption.RefusalRecordID) != refusalID ||
		formatTime(adoption.RecordedAt) != recordedAt {
		return domain.ImagePolicyAdoption{}, errRowInconsistent
	}
	return adoption, nil
}
