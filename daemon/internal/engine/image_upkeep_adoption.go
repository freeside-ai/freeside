package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const imagePolicyAdoptionBatchVersion = "image-policy-adoption/v1"

const imagePolicyAdoptionWithdrawnReason = "Withdrawn: the repository no longer needs this adoption, " +
	"because its tip or admitted image changed."

func imagePolicyAdoptionBatchID(refusal domain.Digest) domain.ProposalBatchID {
	sum := sha256.Sum256([]byte(imagePolicyAdoptionBatchVersion + "\x00" + string(refusal)))
	return domain.ProposalBatchID("batch-image-policy-adoption-" + hex.EncodeToString(sum[:]))
}

func (u *ImageUpkeep) proposeAdoption(
	ctx context.Context, dir string, image domain.ProjectImage, refusal domain.ImageUpkeepRefusal,
) error {
	adoptedHosts, err := adoptedRegistryHosts(ctx, u.Store, u.RepositoryID)
	if err != nil {
		return err
	}
	adoptedSwift, err := adoptedSwiftManifests(ctx, u.Store, u.RepositoryID)
	if err != nil {
		return err
	}
	adoption, adoptable, err := projectimage.DeriveUpkeepAdoption(
		ctx, "git", dir, image, refusal.TipSHA, u.Policy, adoptedHosts, adoptedSwift)
	if err != nil {
		return fmt.Errorf("derive the adoption for refusal %s: %w", refusal.ID, err)
	}
	if !adoptable || !adoptionAnswers(adoption, refusal) {
		u.Logger.Warn("image upkeep: no adoption answers the refusal", "refusal", refusal.ID, "class", refusal.Class)
		return nil
	}
	now := u.Now().UTC()
	return u.Store.Write(ctx, func(tx *store.WriteTx) error {
		project, found, err := u.adoptionProject(ctx, &tx.ReadTx)
		if err != nil {
			return err
		}
		if !found {
			u.Logger.Warn("image upkeep: no configured project of the repository takes the adoption card",
				"repository_id", u.RepositoryID, "refusal", refusal.ID)
			return nil
		}
		params := domain.ImagePolicyAdoptionParameters{
			ProjectID: project, RefusalRecordID: refusal.ID,
			RecipeDigest: adoption.RecipeDigest, RegistryAuthorities: adoption.Hosts,
			SwiftManifests: adoption.SwiftManifests,
		}
		if err := params.Validate(); err != nil {
			u.Logger.Warn("image upkeep: the tip's adoption facts are not a card",
				"refusal", refusal.ID, "error", err)
			return nil
		}
		proposal, err := domain.NewImagePolicyAdoptionProposal(params)
		if err != nil {
			return err
		}
		instance, inserted, err := tx.AllocateProposalInstance(ctx, domain.ProposalAdmissionKey{
			Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: refusal.ID,
		}, imagePolicyAdoptionBatchID(refusal.ID), proposal, now)
		if err != nil || !inserted {
			return err
		}
		_, err = signet.OpenImagePolicyAdoptionItem(ctx, tx, u.Blobs, instance.ID, now)
		return err
	})
}

func adoptionMayAnswer(class domain.ImageUpkeepRefusalClass) bool {
	return class == domain.ImageUpkeepRefusalPolicy || class == domain.ImageUpkeepRefusalSwiftPackageDelta
}

func adoptionAnswers(adoption projectimage.UpkeepAdoption, refusal domain.ImageUpkeepRefusal) bool {
	for _, finding := range refusal.Findings {
		switch finding.Clause {
		case domain.RebuildRefusalRecipeChanged:
			if adoption.RecipeDigest == nil {
				return false
			}
		case domain.RebuildRefusalUndeclaredAuthority, domain.RebuildRefusalNoRegistrySet:
			if len(adoption.Hosts) == 0 {
				return false
			}
		case domain.RebuildRefusalSwiftDependencyChanged:
			if adoption.SwiftManifests == nil {
				return false
			}
		default:
			return false
		}
	}
	return len(refusal.Findings) != 0
}

func (u *ImageUpkeep) adoptionProject(ctx context.Context, tx *store.ReadTx) (domain.ProjectID, bool, error) {
	for _, id := range u.Projects {
		project, err := tx.GetProject(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		if project.RepositoryID == u.RepositoryID {
			return id, true, nil
		}
	}
	return "", false, nil
}

func (u *ImageUpkeep) withdrawAdoptions(ctx context.Context, current *domain.ImageUpkeepRefusal) error {
	stale, err := u.staleAdoptionItems(ctx, current)
	if err != nil || len(stale) == 0 {
		return err
	}
	now := u.Now().UTC()
	return u.Store.Write(ctx, func(tx *store.WriteTx) error {
		for _, id := range stale {
			item, err := tx.GetAttentionItem(ctx, id)
			if err != nil {
				return err
			}
			if item.Status != domain.StatusOpen {
				continue
			}
			item.ItemVersion++
			item, err = item.ConcludeByDaemon(domain.ConcludedBySupersession, now, imagePolicyAdoptionWithdrawnReason, nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, item); err != nil {
				return err
			}
		}
		return nil
	})
}

func (u *ImageUpkeep) staleAdoptionItems(
	ctx context.Context, current *domain.ImageUpkeepRefusal,
) ([]domain.ItemID, error) {
	var stale []domain.ItemID
	err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		for _, project := range u.Projects {
			ids, err := tx.ProposalItemIDsForSubject(
				ctx, domain.OpaqueSubjectHandle(project), domain.EffectImagePolicyAdoption)
			if err != nil {
				return err
			}
			for _, id := range ids {
				item, err := tx.GetAttentionItem(ctx, id)
				if err != nil {
					return err
				}
				if item.Status != domain.StatusOpen {
					continue
				}
				instance, _, err := tx.ProposalForItem(ctx, id)
				if err != nil {
					return err
				}
				if current != nil && instance.Proposal.AdoptionProposal.RefusalRecordID == current.ID {
					continue
				}
				stale = append(stale, id)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("find stale adoption cards: %w", err)
	}
	return stale, nil
}

func (u *ImageUpkeep) PendingAdoption(
	ctx context.Context, refusal domain.ImageUpkeepRefusal,
) (domain.ItemID, bool, error) {
	var (
		itemID  domain.ItemID
		pending bool
	)
	err := u.Store.Read(ctx, func(tx *store.ReadTx) error {
		batch, err := tx.ListProposalBatch(ctx, imagePolicyAdoptionBatchID(refusal.ID))
		if err != nil || len(batch) == 0 {
			return err
		}
		instance := batch[0]
		item, err := tx.GetAttentionItem(ctx, signet.ImagePolicyAdoptionItemID(instance.ID))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		decision, err := tx.ProposalDecisionForInstance(ctx, instance.ID)
		if err != nil {
			return err
		}
		approved := decision != nil && decision.Action == domain.ActionApprove
		itemID, pending = item.ID, item.Status == domain.StatusOpen || approved
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return itemID, pending, nil
}
