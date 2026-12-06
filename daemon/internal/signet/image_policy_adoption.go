package signet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrImagePolicyAdoptionStale = errors.New("image policy adoption card no longer matches the repository")

const imagePolicyAdoptionItemReason = "Decide whether to adopt the image policy this repository's tip needs"

func OpenImagePolicyAdoptionItem(
	ctx context.Context,
	tx *store.WriteTx,
	blobs EvidenceBlobWriter,
	instanceID domain.ProposalInstanceID,
	now time.Time,
) (domain.AttentionItem, error) {
	card, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q: %w", instanceID, err)
	}
	params := card.Proposal.AdoptionProposal
	if card.Proposal.Kind != domain.EffectImagePolicyAdoption || params == nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q: not an adoption card: %w",
			instanceID, domain.ErrEffectProposalInconsistent)
	}
	itemID := ImagePolicyAdoptionItemID(card.ID)
	existing, err := tx.GetAttentionItem(ctx, itemID)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q: %w", instanceID, err)
	}
	subject := domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(card.ProposalBatchID)}
	names, err := tx.DisplayNamesFor(ctx, params.ProjectID, subject)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q: %w", instanceID, err)
	}
	artifact, err := PutProposalEvidence(ctx, tx, blobs, card)
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q artifact: %w", instanceID, err)
	}
	createdAt := now.UTC()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:                itemID,
		ProjectID:         params.ProjectID,
		Subject:           subject,
		Type:              domain.AttentionEffectProposal,
		Priority:          domain.PriorityNormal,
		Reason:            imagePolicyAdoptionItemReason,
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze},
		EvidenceSnapshot:  []domain.Artifact{artifact},
		ItemVersion:       1,
		DisplayNames:      names,
		InterruptionClass: domain.InterruptionPlannedGate,
		Status:            domain.StatusOpen,
		CreatedAt:         &createdAt,
	}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
	if err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q: %w", instanceID, err)
	}
	if err := tx.PutAttentionItem(ctx, item); err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q item: %w", instanceID, err)
	}
	if err := tx.BindProposalItem(ctx, item.ID, card.ID, card.Proposal.Digest, nil); err != nil {
		return domain.AttentionItem{}, fmt.Errorf("open image policy adoption item %q bind: %w", instanceID, err)
	}
	return item, nil
}

func ImagePolicyAdoptionItemID(instanceID domain.ProposalInstanceID) domain.ItemID {
	return domain.ItemID(string(instanceID) + "/effect")
}

func recordImagePolicyAdoption(
	ctx context.Context, tx *store.WriteTx, instanceID domain.ProposalInstanceID, now time.Time,
) error {
	card, err := tx.GetProposalInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	if err := gateImagePolicyAdoptionCurrent(ctx, tx, card); err != nil {
		return err
	}
	_, err = tx.RecordImagePolicyAdoption(ctx, instanceID, now)
	return err
}

func gateImagePolicyAdoptionCurrent(ctx context.Context, tx *store.WriteTx, card domain.ProposalInstance) error {
	refusal, err := tx.GetImageUpkeepRefusal(ctx, card.Proposal.AdoptionProposal.RefusalRecordID)
	if err != nil {
		return err
	}
	pointer, _, found, err := tx.GetAdmittedImagePointer(ctx, refusal.RepositoryID, refusal.Harness)
	if err != nil {
		return err
	}
	if !found || pointer.ImageID != refusal.MeasuredFromImageID {
		return fmt.Errorf("refusal %s was measured from an image that is no longer admitted: %w",
			refusal.ID, ErrImagePolicyAdoptionStale)
	}
	observation, found, err := tx.GetRepositoryTipObservation(ctx, refusal.RepositoryID)
	if err != nil {
		return err
	}
	if found && observation.TipSHA != refusal.TipSHA {
		return fmt.Errorf("refusal %s is for tip %s, and the observed tip is %s: %w",
			refusal.ID, refusal.TipSHA, observation.TipSHA, ErrImagePolicyAdoptionStale)
	}
	return nil
}
