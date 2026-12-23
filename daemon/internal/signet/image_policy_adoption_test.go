package signet_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	adoptionRepositoryID int64            = 42
	adoptionProject      domain.ProjectID = "proj-adopt"
)

var (
	adoptionTip    = strings.Repeat("e", 40)
	adoptionRecipe = domain.Digest("sha256:" + strings.Repeat("d", 64))
)

type adoptionFixture struct {
	fixture
	service  *signet.Service
	instance domain.ProposalInstance
	item     domain.AttentionItem
}

func newAdoptionFixture(t *testing.T) adoptionFixture {
	t.Helper()
	base := newRunFixture(t)
	ctx := t.Context()
	now := *base.now
	project, err := domain.NewProject(adoptionProject, "owner/repo", adoptionRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: adoptionRepositoryID, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
		PreparationCommand: []string{"/prepare"},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("1", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("2", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	refusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: adoptionRepositoryID, Repository: "owner/repo",
		Harness: domain.HarnessClientClaudeCode, TipSHA: adoptionTip, MeasuredFromImageID: image.ID,
		Class: domain.ImageUpkeepRefusalPolicy,
		Findings: []domain.ImageUpkeepClauseFinding{
			{Clause: domain.RebuildRefusalRecipeChanged, Detail: "the recipe changed"},
		},
		RecordedAt: now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := domain.NewImagePolicyAdoptionProposal(domain.ImagePolicyAdoptionParameters{
		ProjectID: adoptionProject, RefusalRecordID: refusal.ID,
		RecipeDigest: new(adoptionRecipe), RegistryAuthorities: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.ProposalInstance
	var item domain.AttentionItem
	if err := base.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		if err := tx.RecordProjectImage(ctx, image); err != nil {
			return err
		}
		if err := tx.AdvanceAdmittedImagePointer(ctx, domain.AdmittedImagePointer{
			RepositoryID: adoptionRepositoryID, Repository: "owner/repo", Harness: domain.HarnessClientClaudeCode,
			ImageID: image.ID, ImageRef: image.ImageRef, AdvancedAt: now.Add(-2 * time.Hour),
		}); err != nil {
			return err
		}
		if _, err := tx.RecordImageUpkeepRefusal(ctx, refusal); err != nil {
			return err
		}
		if err := tx.RecordRepositoryTipObservation(ctx, domain.RepositoryTipObservation{
			RepositoryID: adoptionRepositoryID, Repository: "owner/repo", Branch: "main",
			TipSHA: adoptionTip, ObservedAt: now.Add(-time.Hour),
		}); err != nil {
			return err
		}
		var err error
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: refusal.ID},
			"batch-adoption", proposal, now)
		if err != nil {
			return err
		}
		artifact, err := signet.PutProposalEvidence(ctx, tx, base.blobs, instance)
		if err != nil {
			return err
		}
		item, err = domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(string(instance.ID) + "/effect"), ProjectID: adoptionProject,
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason:            "Decide whether to adopt the image policy this repository's tip needs",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen, CreatedAt: &now,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		return tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, nil)
	}); err != nil {
		t.Fatal(err)
	}
	return adoptionFixture{
		fixture: base, instance: instance, item: item,
		service: signet.NewService(base.store, signet.WithClock(func() time.Time { return *base.now })),
	}
}

func (f adoptionFixture) submit(action domain.Action) error {
	_, err := f.service.Submit(context.Background(), signet.ClientCommand{
		CommandID: "adoption-" + string(action), DeviceID: f.device.ID, ExpectedEntityVersion: 1,
		Payload: signet.DecisionPayload{
			ItemID: f.item.ID, Action: action, ItemVersion: f.item.ItemVersion,
			ArtifactDigests: f.item.ArtifactDigests,
		},
	})
	return err
}

func (f adoptionFixture) adoptions(t *testing.T) (bool, map[domain.Digest]bool) {
	t.Helper()
	ctx := context.Background()
	var (
		found   bool
		recipes map[domain.Digest]bool
	)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if _, found, err = tx.ImagePolicyAdoptionForInstance(ctx, f.instance.ID); err != nil {
			return err
		}
		recipes, err = tx.EffectiveApprovedRecipes(ctx, adoptionRepositoryID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found, recipes
}

func TestEffectProposalFactsHideStoredAdoption(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	if _, err := f.service.GetEffectProposalFacts(t.Context(), f.item.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetEffectProposalFacts = %v, want not found", err)
	}
}

func (f adoptionFixture) assertNothingAdopted(t *testing.T, status domain.ItemStatus, action *domain.Action) {
	t.Helper()
	ctx := t.Context()
	if found, recipes := f.adoptions(t); found || recipes[adoptionRecipe] {
		t.Fatalf("adoption recorded = %t, recipe approved = %t; want neither", found, recipes[adoptionRecipe])
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, f.item.ID)
		if err != nil {
			return err
		}
		decision, err := tx.ProposalDecisionForInstance(ctx, f.instance.ID)
		if err != nil {
			return err
		}
		if item.Status != status || (decision == nil) != (action == nil) ||
			(decision != nil && decision.Action != *action) {
			t.Fatalf("card is %s with decision %+v, want %s with action %v", item.Status, decision, status, action)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestApprovingALeftoverAdoptionCardIsRefused(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	if err := f.submit(domain.ActionApprove); !errors.Is(err, signet.ErrImagePolicyAdoptionStale) {
		t.Fatalf("approve = %v, want ErrImagePolicyAdoptionStale", err)
	}
	f.assertNothingAdopted(t, domain.StatusOpen, nil)
	if err := f.submit(domain.ActionDecline); err != nil {
		t.Fatalf("decline after a refused approval: %v", err)
	}
	f.assertNothingAdopted(t, domain.StatusDismissed, new(domain.ActionDecline))
}
