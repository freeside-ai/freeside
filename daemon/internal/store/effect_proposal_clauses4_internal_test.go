package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRevisionAuthoredByAnotherActionIsRefusedOnRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	policy, err := domain.NewResolvedPolicy("proposal-policy-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	revised, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 20, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	const revisionMessage = `{"intent":"implement_subject","expected_cost_units":20,` +
		`"scope":{"component_count":1,"declared_path_count":1,"touches_control_plane":false}}`
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	var instance domain.ProposalInstance
	err = st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "project-1", at.Add(-time.Hour))
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-1"},
			"batch-1", proposal, at)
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
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(instance.ID), ProjectID: "project-1",
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
			Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
			Reason: "start the accepted work", RequestedDecision: []domain.Action{
				domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze,
			},
			EvidenceSnapshot: []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, proposal.Digest, nil); err != nil {
			return err
		}
		for _, input := range []domain.CommandInput{
			{CommandID: "command-revision", Action: domain.ActionStartWithChanges},
			{CommandID: "command-wrong-action", Action: domain.ActionStart},
		} {
			input.DeviceID, input.ItemID, input.ItemVersion = "device-1", item.ID, item.ItemVersion
			input.ArtifactDigests, input.Message = item.ArtifactDigests, revisionMessage
			command, err := domain.NewCommand(input)
			if err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return err
			}
		}
		return tx.PutProposalRevision(ctx, instance, proposal, revised, "command-revision", at)
	})
	if err != nil {
		t.Fatal(err)
	}
	readRevision := func() error {
		return st.Read(ctx, func(tx *ReadTx) error {
			current, prior, err := tx.authenticatedProposalRevision(ctx, instance, revised.Digest)
			if err == nil && (current.Digest != revised.Digest || prior.Digest != proposal.Digest) {
				t.Fatalf("revision = %s over %s, want %s over %s", current.Digest, prior.Digest, revised.Digest, proposal.Digest)
			}
			return err
		})
	}
	if err := readRevision(); err != nil {
		t.Fatalf("revision authored by start_with_changes error = %v, want it read", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions SET command_id = 'command-wrong-action'
		WHERE command_id = 'command-revision'`); err != nil {
		t.Fatal(err)
	}
	if err := readRevision(); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("revision authored by start with the revision payload error = %v, want row inconsistency", err)
	}
}
