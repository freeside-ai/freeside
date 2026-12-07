package signet_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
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
	image    domain.ProjectImage
	refusal  domain.ImageUpkeepRefusal
	instance domain.ProposalInstance
	item     domain.AttentionItem
	wakes    *int
}

func newAdoptionFixture(t *testing.T) adoptionFixture {
	t.Helper()
	return newAdoptionFixtureFor(t, nil)
}

func newAdoptionFixtureFor(t *testing.T, swift *domain.SwiftManifestAdoption) adoptionFixture {
	t.Helper()
	base := newRunFixture(t)
	ctx := context.Background()
	now := *base.now
	project, err := domain.NewProject(adoptionProject, "owner/repo", adoptionRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	imageInput := domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: adoptionRepositoryID, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
		PreparationCommand: []string{"/prepare"},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("1", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("2", 64)),
	}
	refusalInput := domain.ImageUpkeepRefusalInput{
		RepositoryID: adoptionRepositoryID, Repository: "owner/repo",
		Harness: domain.HarnessClientClaudeCode, TipSHA: adoptionTip,
		Class: domain.ImageUpkeepRefusalPolicy,
		Findings: []domain.ImageUpkeepClauseFinding{
			{Clause: domain.RebuildRefusalRecipeChanged, Detail: "the recipe changed"},
		},
		RecordedAt: now.Add(-time.Hour),
	}
	params := domain.ImagePolicyAdoptionParameters{
		ProjectID: adoptionProject, RecipeDigest: new(adoptionRecipe), RegistryAuthorities: []string{},
	}
	if swift != nil {
		imageInput.Environment = &domain.ProjectImageEnvironment{
			Toolchain: domain.ProjectToolchainSwift, SwiftPackageDir: swift.PackageDir,
			PackageSwiftSHA256: strings.Repeat("0", 64), PackageResolvedSHA256: swift.PackageResolvedSHA256,
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("3", 64)),
		}
		refusalInput.Class = domain.ImageUpkeepRefusalSwiftPackageDelta
		refusalInput.Findings = []domain.ImageUpkeepClauseFinding{
			{Clause: domain.RebuildRefusalSwiftDependencyChanged, Detail: "the candidate changes app/Package.swift"},
		}
		params.RecipeDigest, params.SwiftManifests = nil, swift
	}
	image, err := domain.NewProjectImage(imageInput)
	if err != nil {
		t.Fatal(err)
	}
	refusalInput.MeasuredFromImageID = image.ID
	refusal, err := domain.NewImageUpkeepRefusal(refusalInput)
	if err != nil {
		t.Fatal(err)
	}
	if err := base.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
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
		return tx.RecordRepositoryTipObservation(ctx, domain.RepositoryTipObservation{
			RepositoryID: adoptionRepositoryID, Repository: "owner/repo", Branch: "main",
			TipSHA: adoptionTip, ObservedAt: now.Add(-time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}
	params.RefusalRecordID = refusal.ID
	proposal, err := domain.NewImagePolicyAdoptionProposal(params)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.ProposalInstance
	var item domain.AttentionItem
	if err := base.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: refusal.ID},
			"batch-adoption", proposal, now)
		if err != nil {
			return err
		}
		item, err = signet.OpenImagePolicyAdoptionItem(ctx, tx, base.blobs, instance.ID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wakes := new(int)
	service := signet.NewService(base.store,
		signet.WithClock(func() time.Time { return *base.now }),
		signet.WithImageUpkeepWake(func() { *wakes++ }))
	return adoptionFixture{
		fixture: base, service: service, image: image, refusal: refusal,
		instance: instance, item: item, wakes: wakes,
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

func TestOpenImagePolicyAdoptionItemOpensTheCard(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	item := f.item
	wantActions := []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze}
	if item.ID != signet.ImagePolicyAdoptionItemID(f.instance.ID) ||
		item.Type != domain.AttentionEffectProposal || item.Status != domain.StatusOpen ||
		item.InterruptionClass != domain.InterruptionPlannedGate ||
		item.Subject.Type != domain.SubjectProposalBatch ||
		item.Subject.ID != domain.SubjectID(f.instance.ProposalBatchID) ||
		item.ProjectID != adoptionProject ||
		!slices.Equal(item.RequestedDecision, wantActions) ||
		!slices.Equal(item.ArtifactDigests, []domain.Digest{f.instance.Proposal.Digest}) {
		t.Fatalf("adoption item = %#v", item)
	}
	ctx := context.Background()
	var again domain.AttentionItem
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		again, err = signet.OpenImagePolicyAdoptionItem(ctx, tx, f.blobs, f.instance.ID, (*f.now).Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if again.ID != item.ID || again.ItemVersion != item.ItemVersion || !again.CreatedAt.Equal(*item.CreatedAt) {
		t.Fatalf("reopened item = %#v, want the first item unchanged", again)
	}
}

func TestEffectProposalFactsServeTheAdoptionArm(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	facts, err := f.service.GetEffectProposalFacts(context.Background(), f.item.ID)
	if err != nil {
		t.Fatalf("GetEffectProposalFacts: %v", err)
	}
	adoption := facts.ImagePolicyAdoption
	if facts.EffectKind != domain.EffectImagePolicyAdoption || adoption == nil ||
		facts.SourceIssueClosure != nil || facts.FollowUpFiling != nil || facts.Supersedes != nil {
		t.Fatalf("facts = %#v, want only the adoption arm", facts)
	}
	if adoption.RefusalRecordID != f.refusal.ID || adoption.RecipeDigest == nil ||
		*adoption.RecipeDigest != adoptionRecipe || adoption.RegistryAuthorities == nil ||
		len(adoption.RegistryAuthorities) != 0 {
		t.Fatalf("adoption facts = %#v", adoption)
	}
	wantRepository := domain.FollowUpFilingRepository{Repo: "owner/repo", RepositoryID: adoptionRepositoryID}
	if adoption.Repository != wantRepository {
		t.Fatalf("adoption repository = %+v, want the project's %+v", adoption.Repository, wantRepository)
	}
	renamed, err := domain.NewProject(adoptionProject, "owner/renamed", adoptionRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.RegisterProject(context.Background(), renamed)
	}); err != nil {
		t.Fatal(err)
	}
	facts, err = f.service.GetEffectProposalFacts(context.Background(), f.item.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantRepository.Repo = renamed.Repo
	if facts.ImagePolicyAdoption == nil || facts.ImagePolicyAdoption.Repository != wantRepository {
		t.Fatalf("adoption facts after a rename = %+v, want repository %+v", facts.ImagePolicyAdoption, wantRepository)
	}
}

func TestEffectProposalFactsNameTheChangedSwiftManifests(t *testing.T) {
	t.Parallel()
	adopted := domain.SwiftManifestAdoption{
		PackageDir: "app", PackageSwiftSHA256: strings.Repeat("4", 64), PackageResolvedSHA256: strings.Repeat("5", 64),
	}
	f := newAdoptionFixtureFor(t, &adopted)
	facts, err := f.service.GetEffectProposalFacts(context.Background(), f.item.ID)
	if err != nil {
		t.Fatalf("GetEffectProposalFacts: %v", err)
	}
	want := signet.SwiftManifestAdoptionFacts{
		PackageDir: "app", ChangedManifests: []string{"app/Package.swift"},
		PackageSwiftSHA256: adopted.PackageSwiftSHA256, PackageResolvedSHA256: adopted.PackageResolvedSHA256,
	}
	adoption := facts.ImagePolicyAdoption
	if adoption == nil || adoption.RecipeDigest != nil || adoption.SwiftManifests == nil ||
		!reflect.DeepEqual(*adoption.SwiftManifests, want) {
		t.Fatalf("adoption facts = %+v, want Swift manifests %+v", adoption, want)
	}
	if err := f.submit(domain.ActionApprove); err != nil {
		t.Fatal(err)
	}
	var manifests []domain.SwiftManifestAdoption
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		manifests, err = tx.AdoptedSwiftManifests(context.Background(), adoptionRepositoryID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(manifests, []domain.SwiftManifestAdoption{adopted}) {
		t.Fatalf("adopted Swift manifests = %+v, want %+v", manifests, adopted)
	}
}

func TestApprovingAnAdoptionCardRecordsTheAdoption(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	if found, recipes := f.adoptions(t); found || recipes[adoptionRecipe] {
		t.Fatal("adoption recorded before the card was decided")
	}
	if err := f.submit(domain.ActionApprove); err != nil {
		t.Fatalf("approve: %v", err)
	}
	found, recipes := f.adoptions(t)
	if !found || !recipes[adoptionRecipe] {
		t.Fatalf("after approve: adoption found=%v, recipe adopted=%v", found, recipes[adoptionRecipe])
	}
	if *f.wakes != 1 {
		t.Fatalf("upkeep wakes = %d, want 1", *f.wakes)
	}
}

func TestDecliningAnAdoptionCardRecordsNothing(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	if err := f.submit(domain.ActionDecline); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if found, recipes := f.adoptions(t); found || recipes[adoptionRecipe] {
		t.Fatal("decline recorded an adoption")
	}
	if *f.wakes != 0 {
		t.Fatalf("upkeep wakes = %d, want 0", *f.wakes)
	}
}

func TestApprovingAStaleAdoptionCardRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		stale func(t *testing.T, f adoptionFixture, tx *store.InternalTx) error
	}{
		{
			name: "tip moved",
			stale: func(_ *testing.T, f adoptionFixture, tx *store.InternalTx) error {
				return tx.RecordRepositoryTipObservation(context.Background(), domain.RepositoryTipObservation{
					RepositoryID: adoptionRepositoryID, Repository: "owner/repo", Branch: "main",
					TipSHA: strings.Repeat("f", 40), ObservedAt: *f.now,
				})
			},
		},
		{
			name: "admitted image changed",
			stale: func(t *testing.T, f adoptionFixture, tx *store.InternalTx) error {
				input := domain.ProjectImageInput{
					Repository: "owner/repo", RepositoryID: adoptionRepositoryID, CommitSHA: adoptionTip,
					RecipeDigest:       f.image.RecipeDigest,
					PreparationCommand: f.image.PreparationCommand,
					BaseImageRef:       f.image.BaseImageRef,
					ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("3", 64)),
				}
				next, err := domain.NewProjectImage(input)
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.RecordProjectImage(context.Background(), next); err != nil {
					return err
				}
				return tx.AdvanceAdmittedImagePointer(context.Background(), domain.AdmittedImagePointer{
					RepositoryID: adoptionRepositoryID, Repository: "owner/repo", Harness: domain.HarnessClientClaudeCode,
					ImageID: next.ID, ImageRef: next.ImageRef, AdvancedAt: *f.now,
				})
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAdoptionFixture(t)
			ctx := context.Background()
			if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return test.stale(t, f, tx)
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.submit(domain.ActionApprove); !errors.Is(err, signet.ErrImagePolicyAdoptionStale) {
				t.Fatalf("approve stale card = %v, want ErrImagePolicyAdoptionStale", err)
			}
			if found, recipes := f.adoptions(t); found || recipes[adoptionRecipe] {
				t.Fatal("stale approve recorded an adoption")
			}
			var item domain.AttentionItem
			if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				item, err = tx.GetAttentionItem(ctx, f.item.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if item.Status != domain.StatusOpen || *f.wakes != 0 {
				t.Fatalf("after stale approve: status %s, wakes %d; want open, 0", item.Status, *f.wakes)
			}
		})
	}
}

func TestOpenImagePolicyAdoptionItemReturnsTheDecidedItem(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	if err := f.submit(domain.ActionDecline); err != nil {
		t.Fatalf("decline: %v", err)
	}
	ctx := context.Background()
	var again domain.AttentionItem
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		again, err = signet.OpenImagePolicyAdoptionItem(ctx, tx, f.blobs, f.instance.ID, *f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if again.ID != f.item.ID || again.Status != domain.StatusDismissed {
		t.Fatalf("reopened decided item = %s %s, want %s dismissed", again.ID, again.Status, f.item.ID)
	}
}

func TestApprovingAnAdoptionCardChecksTheTipOnlyWhenOneIsObserved(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		admitted bool
		want     error
	}{
		"no tip observed":   {admitted: true},
		"no image admitted": {admitted: false, want: signet.ErrImagePolicyAdoptionStale},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAdoptionFixture(t)
			ctx := context.Background()
			const repositoryID int64 = 43
			project, err := domain.NewProject("proj-unobserved", "owner/unobserved", repositoryID)
			if err != nil {
				t.Fatal(err)
			}
			image, err := domain.NewProjectImage(domain.ProjectImageInput{
				Repository: "owner/unobserved", RepositoryID: repositoryID, CommitSHA: strings.Repeat("a", 40),
				RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
				PreparationCommand: []string{"/prepare"},
				BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("1", 64)),
				ImageRef:           domain.ImageRef("ghcr.io/owner/unobserved@sha256:" + strings.Repeat("4", 64)),
			})
			if err != nil {
				t.Fatal(err)
			}
			refusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
				RepositoryID: repositoryID, Repository: "owner/unobserved",
				Harness: domain.HarnessClientClaudeCode, TipSHA: adoptionTip, MeasuredFromImageID: image.ID,
				Class: domain.ImageUpkeepRefusalPolicy,
				Findings: []domain.ImageUpkeepClauseFinding{
					{Clause: domain.RebuildRefusalRecipeChanged, Detail: "the recipe changed"},
				},
				RecordedAt: f.now.Add(-time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if err := tx.RegisterProject(ctx, project); err != nil {
					return err
				}
				if err := tx.RecordProjectImage(ctx, image); err != nil {
					return err
				}
				if test.admitted {
					if err := tx.AdvanceAdmittedImagePointer(ctx, domain.AdmittedImagePointer{
						RepositoryID: repositoryID, Repository: "owner/unobserved", Harness: domain.HarnessClientClaudeCode,
						ImageID: image.ID, ImageRef: image.ImageRef, AdvancedAt: f.now.Add(-2 * time.Hour),
					}); err != nil {
						return err
					}
				}
				_, err := tx.RecordImageUpkeepRefusal(ctx, refusal)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			proposal, err := domain.NewImagePolicyAdoptionProposal(domain.ImagePolicyAdoptionParameters{
				ProjectID: project.ID, RefusalRecordID: refusal.ID,
				RecipeDigest: new(adoptionRecipe), RegistryAuthorities: []string{},
			})
			if err != nil {
				t.Fatal(err)
			}
			var (
				instance domain.ProposalInstance
				item     domain.AttentionItem
			)
			if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
				var err error
				instance, _, err = tx.AllocateProposalInstance(ctx,
					domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: refusal.ID},
					"batch-unobserved", proposal, *f.now)
				if err != nil {
					return err
				}
				item, err = signet.OpenImagePolicyAdoptionItem(ctx, tx, f.blobs, instance.ID, *f.now)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			_, err = f.service.Submit(ctx, signet.ClientCommand{
				CommandID: "unobserved-approve", DeviceID: f.device.ID, ExpectedEntityVersion: 1,
				Payload: signet.DecisionPayload{
					ItemID: item.ID, Action: domain.ActionApprove, ItemVersion: item.ItemVersion,
					ArtifactDigests: item.ArtifactDigests,
				},
			})
			if !errors.Is(err, test.want) {
				t.Fatalf("approve = %v, want %v", err, test.want)
			}
			var found bool
			if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				_, found, err = tx.ImagePolicyAdoptionForInstance(ctx, instance.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if found != (test.want == nil) {
				t.Fatalf("adoption recorded = %t, want %t", found, test.want == nil)
			}
		})
	}
}

func TestImagePolicyAdoptionItemReasonIsFixedDaemonText(t *testing.T) {
	t.Parallel()
	f := newAdoptionFixture(t)
	const want = "Decide whether to adopt the image policy this repository's tip needs"
	if f.item.Reason != want {
		t.Fatalf("adoption item reason = %q, want the fixed %q", f.item.Reason, want)
	}
}
