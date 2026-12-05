package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (fx adoptionFixture) approveAs(t *testing.T, instance domain.ProposalInstance, commandID string) {
	t.Helper()
	ctx := context.Background()
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(string(instance.ID) + "/effect"), ProjectID: adoptingProjectID,
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason:            "Decide whether to adopt the image policy",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, nil); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: commandID, DeviceID: "device-1",
			ItemID: item.ID, ItemVersion: item.ItemVersion,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, domain.ActionApprove,
			&instance.Proposal.Digest, adoptionAt.Add(time.Hour))
	}); err != nil {
		t.Fatalf("approve %s: %v", instance.ID, err)
	}
}

func (fx adoptionFixture) adoptHosts(
	t *testing.T, refusal domain.ImageUpkeepRefusal, hosts []string, commandID string, at time.Time,
) domain.ImagePolicyAdoption {
	t.Helper()
	params := fx.params()
	params.RefusalRecordID, params.RecipeDigest, params.RegistryAuthorities = refusal.ID, nil, hosts
	instance, _, err := fx.admit(t, params)
	if err != nil {
		t.Fatal(err)
	}
	fx.approveAs(t, instance, commandID)
	adoption, err := fx.record(t, instance.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	return adoption
}

func TestRecordImagePolicyAdoptionRegatesAnApprovedCardAgainstCurrentRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionApprove)
	if _, err := fx.s.db.ExecContext(ctx, `DELETE FROM image_upkeep_refusals WHERE id = ?`, fx.refusal.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.record(t, instance.ID, adoptionAt.Add(2*time.Hour)); !errors.Is(err, domain.ErrImagePolicyAdoptionUnbacked) {
		t.Fatalf("record of an approved card whose refusal is gone = %v, want ErrImagePolicyAdoptionUnbacked", err)
	}
}

func TestImagePolicyAdoptionsListInRecordedOrderAndMergeTheirHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	second := fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
		domain.RebuildRefusalUndeclaredAuthority)
	first := fx.adoptHosts(t, second, []string{"b.example.com", "d.example.com"},
		"command-first", adoptionAt.Add(2*time.Hour))
	later := fx.adoptHosts(t, fx.refusal, []string{"a.example.com", "b.example.com"},
		"command-later", adoptionAt.Add(3*time.Hour))
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		list, err := tx.ListImagePolicyAdoptions(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		ids := make([]domain.Digest, 0, len(list))
		for _, adoption := range list {
			ids = append(ids, adoption.ID)
		}
		if !slices.Equal(ids, []domain.Digest{first.ID, later.ID}) {
			t.Errorf("adoptions = %v, want %v in recorded order", ids, []domain.Digest{first.ID, later.ID})
		}
		hosts, err := tx.AdoptedRegistryHosts(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		if want := []string{"a.example.com", "b.example.com", "d.example.com"}; !slices.Equal(hosts, want) {
			t.Errorf("adopted hosts = %v, want %v", hosts, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImagePolicyAdoptionRowFailsClosedWhenAnyColumnOrItsBodyIsRewritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, rewrite := range map[string]func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption){
		"id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			fx.exec(t, `UPDATE image_policy_adoptions SET id = ? WHERE id = ?`, "adoption-rewritten", adoption.ID)
		},
		"instance_id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			params := fx.params()
			params.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUndeclaredAuthority,
				domain.RebuildRefusalUnpinnedSource).ID
			other, _, err := fx.admit(t, params)
			if err != nil {
				t.Fatal(err)
			}
			fx.exec(t, `UPDATE image_policy_adoptions SET instance_id = ? WHERE id = ?`, other.ID, adoption.ID)
		},
		"refusal_id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			other := fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged)
			fx.exec(t, `UPDATE image_policy_adoptions SET refusal_id = ? WHERE id = ?`, other.ID, adoption.ID)
		},
		"recorded_at": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			fx.exec(t, `UPDATE image_policy_adoptions SET recorded_at = ? WHERE id = ?`,
				formatTime(adoption.RecordedAt.Add(time.Minute)), adoption.ID)
		},
		"body under its old id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			adoption.Repository = "owner/renamed"
			body, err := json.Marshal(adoption)
			if err != nil {
				t.Fatal(err)
			}
			fx.exec(t, `UPDATE image_policy_adoptions SET body = ? WHERE id = ?`, string(body), adoption.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newAdoptionFixture(t)
			rewrite(t, fx, fx.adopt(t))
			if err := fx.s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
				return err
			}); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("effective set over a rewritten %s = %v, want errRowInconsistent", name, err)
			}
		})
	}
}

func (fx adoptionFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := fx.s.db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}
