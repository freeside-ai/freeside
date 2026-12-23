package engine

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func seedImagePolicyAdoption(
	t *testing.T, st *store.Store, params domain.ImagePolicyAdoptionParameters, at time.Time,
) {
	t.Helper()
	ctx := t.Context()
	proposal, err := domain.NewImagePolicyAdoptionProposal(params)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		instance, _, err := tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: params.RefusalRecordID},
			"batch-adopt", proposal, at)
		if err != nil {
			return err
		}
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		card, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(string(instance.ID) + "/effect"), ProjectID: params.ProjectID,
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason:            "Decide whether to adopt the image policy this repository's tip needs",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen, CreatedAt: &at,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, card); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, card.ID, instance.ID, instance.Proposal.Digest, nil); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "adopt", DeviceID: "device-adopt", ItemID: card.ID, ItemVersion: card.ItemVersion,
			ArtifactDigests: card.ArtifactDigests, Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		if err := tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, command.Action,
			&instance.Proposal.Digest, at); err != nil {
			return err
		}
		_, err = tx.RecordImagePolicyAdoption(ctx, instance.ID, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
