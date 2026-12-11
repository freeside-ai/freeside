package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const adoptionProject domain.ProjectID = "proj-upkeep"

const (
	adoptionOtherRecipe  = `{"commands":[["npm","run","check"]],"capture":"none"}`
	adoptionThirdRecipe  = `{"commands":[["npm","run","lint"]],"capture":"none"}`
	adoptionUndeclaredAt = "registry.example.com"
)

var upkeepUndeclaredLock = upkeepLockfile(upkeepHeadJSON, upkeepLeft,
	`"node_modules/right":{"version":"2.0.0","resolved":"https://`+adoptionUndeclaredAt+
		`/right/-/right-2.0.0.tgz","integrity":"`+upkeepIntegrity+`"}`)

type adoptionHarness struct {
	*upkeepHarness
	service *signet.Service
	wakes   int
}

func newAdoptionHarness(t *testing.T, registrySet string) (*adoptionHarness, string) {
	t.Helper()
	return newAdoptionHarnessFrom(t, registrySet, upkeepRepo.npmBase, nil)
}

func newAdoptionHarnessFrom(
	t *testing.T, registrySet string, base func(upkeepRepo) string, environment *domain.ProjectImageEnvironment,
) (*adoptionHarness, string) {
	t.Helper()
	ctx := context.Background()
	st := openUpkeepStore(t)
	repo := newUpkeepRepo(t)
	built := base(repo)
	h := &adoptionHarness{upkeepHarness: newUpkeepHarness(t, st, repo, registrySet)}
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.upkeep.Projects = []domain.ProjectID{"proj-unregistered", adoptionProject}
	h.upkeep.Blobs = blobs
	h.upkeep.AdoptionPending = h.upkeep.PendingAdoption
	project, err := domain.NewProject(adoptionProject, "owner/repo", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-1", DisplayName: "phone", Status: domain.DeviceActive,
			PairedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
			Scope:    domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	h.service = signet.NewService(st,
		signet.WithClock(func() time.Time { return time.Date(2026, 10, 27, 13, 0, 0, 0, time.UTC) }),
		signet.WithImageUpkeepWake(func() { h.wakes++ }))
	h.seed(upkeepImage(t, built, func(input *domain.ProjectImageInput) {
		if environment != nil {
			input.Environment = environment
		}
		input.Environment.PreparationDigest = projectimage.PreparationDigest()
	}))
	return h, built
}

func (h *adoptionHarness) advanceTip(changes map[string]string) string {
	h.t.Helper()
	tip := h.repo.commit(changes)
	h.observeTip(tip)
	if err := h.upkeep.RunAll(context.Background()); err != nil {
		h.t.Fatalf("RunAll at %s: %v", tip, err)
	}
	return tip
}

func (h *adoptionHarness) cards() []domain.AttentionItem {
	h.t.Helper()
	ctx := context.Background()
	var items []domain.AttentionItem
	if err := h.st.Read(ctx, func(tx *store.ReadTx) error {
		ids, err := tx.ProposalItemIDsForSubject(
			ctx, domain.OpaqueSubjectHandle(adoptionProject), domain.EffectImagePolicyAdoption)
		if err != nil {
			return err
		}
		for _, id := range ids {
			item, err := tx.GetAttentionItem(ctx, id)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
	return items
}

func (h *adoptionHarness) onlyCard() (domain.AttentionItem, domain.ImagePolicyAdoptionParameters) {
	h.t.Helper()
	cards := h.cards()
	if len(cards) != 1 {
		h.t.Fatalf("adoption cards = %d, want 1", len(cards))
	}
	return cards[0], h.cardParams(cards[0].ID)
}

func (h *adoptionHarness) cardParams(id domain.ItemID) domain.ImagePolicyAdoptionParameters {
	h.t.Helper()
	var params domain.ImagePolicyAdoptionParameters
	if err := h.st.Read(context.Background(), func(tx *store.ReadTx) error {
		instance, _, err := tx.ProposalForItem(context.Background(), id)
		params = *instance.Proposal.AdoptionProposal
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return params
}

func (h *adoptionHarness) decide(item domain.AttentionItem, action domain.Action) {
	h.t.Helper()
	if _, err := h.service.Submit(context.Background(), signet.ClientCommand{
		CommandID: "decide-" + string(item.ID), DeviceID: "device-1", ExpectedEntityVersion: 1,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, Action: action, ItemVersion: item.ItemVersion,
			ArtifactDigests: item.ArtifactDigests,
		},
	}); err != nil {
		h.t.Fatalf("%s %s: %v", action, item.ID, err)
	}
}

func (h *adoptionHarness) pending() *domain.ImageUpkeepHold {
	h.t.Helper()
	hold, err := h.upkeep.PendingResolution(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return hold
}

func TestImageUpkeepAdoptsAChangedRecipe(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	tip := h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	adopted := verify.RecipeDigest([]byte(adoptionOtherRecipe))

	card, params := h.onlyCard()
	if card.Status != domain.StatusOpen || params.ProjectID != adoptionProject ||
		params.RecipeDigest == nil || *params.RecipeDigest != adopted || len(params.RegistryAuthorities) != 0 {
		t.Fatalf("card %s %#v, want an open card for recipe %s", card.Status, params, adopted)
	}
	if hold := h.pending(); hold == nil || hold.Pending != domain.ImageUpkeepPendingAdoptionProposal ||
		hold.ProposalItemID == nil || *hold.ProposalItemID != card.ID {
		t.Fatalf("hold before approve = %#v, want the adoption card", hold)
	}

	h.decide(card, domain.ActionApprove)
	if h.wakes != 1 {
		t.Fatalf("upkeep wakes = %d, want 1", h.wakes)
	}
	if hold := h.pending(); hold == nil || hold.Pending != domain.ImageUpkeepPendingAdoptionProposal {
		t.Fatalf("hold between approve and the pass = %#v, want the adoption card", hold)
	}
	if err := h.upkeep.RunAll(context.Background()); err != nil {
		t.Fatalf("RunAll after approve: %v", err)
	}
	pointed := h.pointer()
	if pointed.CommitSHA != tip || pointed.RecipeDigest != adopted {
		t.Fatalf("pointer = %s with recipe %s, want %s with %s", pointed.CommitSHA, pointed.RecipeDigest, tip, adopted)
	}
	if request := h.builder.requests[len(h.builder.requests)-1]; string(request.Recipe) != adoptionOtherRecipe ||
		!strings.HasPrefix(request.RefTag, "adopt-") {
		t.Fatalf("build request recipe %q tag %q, want the tip's recipe under an adopt- tag",
			request.Recipe, request.RefTag)
	}
	if hold := h.pending(); hold != nil {
		t.Fatalf("hold after the new image = %#v, want none", hold)
	}

	run := seedRunPolicy(t, h.st, domain.Run{
		ID: "run-recipes", ProjectID: adoptionProject, SpecDigest: agentTestDigest("4"),
	}, nil)
	for _, test := range []struct {
		repositoryID int64
		want         bool
	}{{42, true}, {7, false}} {
		w := &productionPublicationWorkflow{
			store: h.st,
			projectAuthority: FixedProjectAuthority(ProjectAuthority{
				ProjectID: adoptionProject, RepositoryID: test.repositoryID,
			}),
			operatorRecipes: map[domain.Digest]bool{verify.RecipeDigest([]byte(upkeepRecipe)): true},
		}
		recipes, err := w.recipes(context.Background(), run.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		if recipes[adopted] != test.want || !recipes[verify.RecipeDigest([]byte(upkeepRecipe))] {
			t.Fatalf("repository %d recipes = %v, want adopted %v beside the operator's", test.repositoryID, recipes, test.want)
		}
	}
}

func TestImageUpkeepAdoptsARegistryHost(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	tip := h.advanceTip(map[string]string{
		"package.json": upkeepHeadJSON, "package-lock.json": upkeepUndeclaredLock,
	})
	card, params := h.onlyCard()
	if params.RecipeDigest != nil || !slices.Equal(params.RegistryAuthorities, []string{adoptionUndeclaredAt}) {
		t.Fatalf("card parameters = %#v, want only %s", params, adoptionUndeclaredAt)
	}
	before := h.pointer()
	h.decide(card, domain.ActionApprove)
	if err := h.upkeep.RunAll(context.Background()); err != nil {
		t.Fatalf("RunAll after approve: %v", err)
	}
	pointed := h.pointer()
	if pointed.CommitSHA != tip || pointed.RecipeDigest != before.RecipeDigest {
		t.Fatalf("pointer = %s with recipe %s, want %s keeping %s",
			pointed.CommitSHA, pointed.RecipeDigest, tip, before.RecipeDigest)
	}
	if request := h.builder.requests[len(h.builder.requests)-1]; !strings.HasPrefix(request.RefTag, "rebuild-") {
		t.Fatalf("build request tag %q, want an ordinary rebuild", request.RefTag)
	}
	if hold := h.pending(); hold != nil {
		t.Fatalf("hold after the rebuild = %#v, want none", hold)
	}
}

func TestImageUpkeepRaisesOneCardPerRefusal(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	for range 2 {
		if err := h.upkeep.RunAll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if card, _ := h.onlyCard(); card.Status != domain.StatusOpen {
		t.Fatalf("card status after reruns = %s, want open", card.Status)
	}
}

func TestImageUpkeepRaisesNoCardForARepair(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{
		verify.DefaultRecipePath: adoptionOtherRecipe,
		"package.json":           upkeepHeadJSON, "package-lock.json": upkeepUnpinnedLock,
	})
	if cards := h.cards(); len(cards) != 0 {
		t.Fatalf("adoption cards for a repair = %d, want 0", len(cards))
	}
	if refusals := h.refusals(); len(refusals) != 1 || refusals[0].Class == domain.ImageUpkeepRefusalPolicy {
		t.Fatalf("refusals = %#v, want one that is not policy", refusals)
	}
	if hold := h.pending(); hold != nil {
		t.Fatalf("hold for a repair = %#v, want none", hold)
	}
}

func TestImageUpkeepDeclinedCardLeavesWorkBlocked(t *testing.T) {
	t.Parallel()
	h, built := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	card, _ := h.onlyCard()
	h.decide(card, domain.ActionDecline)
	if h.wakes != 0 {
		t.Fatalf("upkeep wakes after decline = %d, want 0", h.wakes)
	}
	if hold := h.pending(); hold != nil {
		t.Fatalf("hold after decline = %#v, want none", hold)
	}
	if err := h.upkeep.RunAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pointed := h.pointer(); pointed.CommitSHA != built {
		t.Fatalf("pointer moved to %s after decline, want %s", pointed.CommitSHA, built)
	}
	if card, _ := h.onlyCard(); card.Status != domain.StatusDismissed {
		t.Fatalf("declined card status = %s, want dismissed", card.Status)
	}
}

func TestImageUpkeepWithdrawsACardTheTipMovedPast(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	first, _ := h.onlyCard()
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionThirdRecipe})
	cards := h.cards()
	if len(cards) != 2 {
		t.Fatalf("adoption cards = %d, want 2", len(cards))
	}
	third := verify.RecipeDigest([]byte(adoptionThirdRecipe))
	for _, card := range cards {
		want := domain.StatusOpen
		if card.ID == first.ID {
			want = domain.StatusSuperseded
		}
		if card.Status != want {
			t.Fatalf("card %s status = %s, want %s", card.ID, card.Status, want)
		}
	}
	hold := h.pending()
	if hold == nil || hold.ProposalItemID == nil || *hold.ProposalItemID == first.ID {
		t.Fatalf("hold = %#v, want the newer card", hold)
	}
	var params domain.ImagePolicyAdoptionParameters
	if err := h.st.Read(context.Background(), func(tx *store.ReadTx) error {
		instance, _, err := tx.ProposalForItem(context.Background(), *hold.ProposalItemID)
		params = *instance.Proposal.AdoptionProposal
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if params.RecipeDigest == nil || *params.RecipeDigest != third {
		t.Fatalf("pending card recipe = %v, want %s", params.RecipeDigest, third)
	}
}

func TestImageUpkeepRetriesAFailedAdoptedBuild(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		fail      error
		rebuilds  bool
		wantClass domain.ImageUpkeepRefusalClass
	}{
		{name: "host fault", fail: errors.New("the container runtime is gone"), rebuilds: true},
		{name: "proof failure", fail: projectimage.ErrProofFailed, wantClass: domain.ImageUpkeepRefusalRepair},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			h, built := newAdoptionHarness(t, upkeepRegistrySet)
			tip := h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
			card, _ := h.onlyCard()
			h.decide(card, domain.ActionApprove)
			h.builder.fail = test.fail
			_ = h.upkeep.RunAll(ctx)
			h.builder.fail = nil
			attempts := len(h.builder.requests)

			if err := h.upkeep.RunScheduled(ctx); err != nil {
				t.Fatalf("RunScheduled: %v", err)
			}
			if test.rebuilds {
				if pointed := h.pointer(); pointed.CommitSHA != tip {
					t.Fatalf("pointer = %s after the backstop pass, want %s", pointed.CommitSHA, tip)
				}
				return
			}
			if len(h.builder.requests) != attempts || h.pointer().CommitSHA != built {
				t.Fatalf("the backstop pass rebuilt past a recorded repair")
			}
			hold := h.pending()
			if hold != nil && hold.Pending == domain.ImageUpkeepPendingAdoptionProposal {
				t.Fatalf("hold = %#v, want the repair's, not the approved card", hold)
			}
			refusals := h.refusals()
			if last := refusals[len(refusals)-1]; last.Class != test.wantClass {
				t.Fatalf("last refusal class = %s, want %s", last.Class, test.wantClass)
			}
		})
	}
}

func TestImageUpkeepRaisesNoCardForAnUnnamableHost(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	lock := upkeepLockfile(upkeepHeadJSON, upkeepLeft,
		`"node_modules/right":{"version":"2.0.0","resolved":"https://`+adoptionUndeclaredAt+
			`:8443/right/-/right-2.0.0.tgz","integrity":"`+upkeepIntegrity+`"}`)
	h.advanceTip(map[string]string{"package.json": upkeepHeadJSON, "package-lock.json": lock})
	if cards := h.cards(); len(cards) != 0 {
		t.Fatalf("adoption cards = %d, want 0", len(cards))
	}
	if refusals := h.refusals(); len(refusals) != 1 {
		t.Fatalf("refusals = %#v, want one", refusals)
	}
}

func TestAdoptionAnswersOnlyWhenEveryFindingHasItsFact(t *testing.T) {
	t.Parallel()
	digest := verify.RecipeDigest([]byte(adoptionOtherRecipe))
	refusal := func(clauses ...domain.RebuildRefusal) domain.ImageUpkeepRefusal {
		var findings []domain.ImageUpkeepClauseFinding
		for _, clause := range clauses {
			findings = append(findings, domain.ImageUpkeepClauseFinding{Clause: clause})
		}
		return domain.ImageUpkeepRefusal{Findings: findings}
	}
	full := projectimage.UpkeepAdoption{RecipeDigest: &digest, Hosts: []string{adoptionUndeclaredAt}}
	swift := swiftAdoptionOf(adoptionCommentedSwift, adoptionPackageResolved)
	for name, test := range map[string]struct {
		adoption projectimage.UpkeepAdoption
		refusal  domain.ImageUpkeepRefusal
		want     bool
	}{
		"recipe and host answered": {full, refusal(domain.RebuildRefusalRecipeChanged,
			domain.RebuildRefusalUndeclaredAuthority, domain.RebuildRefusalNoRegistrySet), true},
		"changed recipe without the tip's digest": {
			projectimage.UpkeepAdoption{Hosts: full.Hosts},
			refusal(domain.RebuildRefusalRecipeChanged), false,
		},
		"undeclared authority without a host": {
			projectimage.UpkeepAdoption{RecipeDigest: &digest, Hosts: []string{}},
			refusal(domain.RebuildRefusalUndeclaredAuthority), false,
		},
		"no registry set without a host": {
			projectimage.UpkeepAdoption{RecipeDigest: &digest, Hosts: []string{}},
			refusal(domain.RebuildRefusalNoRegistrySet), false,
		},
		"a clause no adoption answers": {
			full,
			refusal(domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUnpinnedSource), false,
		},
		"no findings": {full, refusal(), false},
		"Swift change answered": {
			projectimage.UpkeepAdoption{Hosts: []string{}, SwiftManifests: &swift},
			refusal(domain.RebuildRefusalSwiftDependencyChanged), true,
		},
		"Swift change without the tip's manifests": {
			full, refusal(domain.RebuildRefusalSwiftDependencyChanged), false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := adoptionAnswers(test.adoption, test.refusal); got != test.want {
				t.Fatalf("adoptionAnswers = %t, want %t", got, test.want)
			}
		})
	}
}

func TestImageUpkeepRaisesNoCardForATipWithoutARecipe(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.repo.git("rm", "-q", verify.DefaultRecipePath)
	h.advanceTip(map[string]string{"package.json": upkeepHeadJSON, "package-lock.json": upkeepUndeclaredLock})
	if cards := h.cards(); len(cards) != 0 {
		t.Fatalf("adoption cards = %d, want 0", len(cards))
	}
	if refusals := h.refusals(); len(refusals) != 1 {
		t.Fatalf("refusals = %#v, want one", refusals)
	}
}

func TestImageUpkeepRaisesNoCardForMoreHostsThanACardCarries(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	members := []string{upkeepLeft}
	dependencies := []string{`"left":"^1.0.0"`}
	for index := range domain.MaxImagePolicyAdoptionAuthorities + 1 {
		name := fmt.Sprintf("dep%02d", index)
		dependencies = append(dependencies, `"`+name+`":"^1.0.0"`)
		members = append(members, `"node_modules/`+name+`":{"version":"1.0.0","resolved":"https://`+
			name+`.example.com/`+name+`/-/`+name+`-1.0.0.tgz","integrity":"`+upkeepIntegrity+`"}`)
	}
	manifest := `{"name":"app","dependencies":{` + strings.Join(dependencies, ",") + `}}`
	h.advanceTip(map[string]string{
		"package.json": manifest, "package-lock.json": upkeepLockfile(manifest, members...),
	})
	if cards := h.cards(); len(cards) != 0 {
		t.Fatalf("adoption cards = %d, want 0", len(cards))
	}
	if refusals := h.refusals(); len(refusals) != 1 {
		t.Fatalf("refusals = %#v, want one", refusals)
	}
}

func TestImageUpkeepFilesTheCardUnderTheFirstProjectOnItsRepository(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	ctx := context.Background()
	for _, registration := range []struct {
		id           domain.ProjectID
		repositoryID int64
	}{{"proj-elsewhere", 43}, {"proj-later", 42}} {
		project, err := domain.NewProject(registration.id, "owner/repo", registration.repositoryID)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.st.Write(ctx, func(tx *store.WriteTx) error { return tx.RegisterProject(ctx, project) }); err != nil {
			t.Fatal(err)
		}
	}
	h.upkeep.Projects = []domain.ProjectID{"proj-unregistered", "proj-elsewhere", adoptionProject, "proj-later"}
	var got domain.ProjectID
	if err := h.st.Read(ctx, func(tx *store.ReadTx) error {
		project, found, err := h.upkeep.adoptionProject(ctx, tx)
		if !found {
			t.Fatal("no project found")
		}
		got = project
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got != adoptionProject {
		t.Fatalf("adoption project = %s, want %s", got, adoptionProject)
	}
}

func TestImageUpkeepWithdrawsEveryCardOnceATipSettlesWithoutARefusal(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	card, _ := h.onlyCard()
	refusals := h.refusals()
	if len(refusals) != 1 {
		t.Fatalf("refusals = %#v, want one", refusals)
	}
	h.advanceTip(map[string]string{verify.DefaultRecipePath: upkeepRecipe})
	if withdrawn, _ := h.onlyCard(); withdrawn.Status != domain.StatusSuperseded {
		t.Fatalf("card status after the tip settled = %s, want superseded", withdrawn.Status)
	}
	item, pending, err := h.upkeep.PendingAdoption(context.Background(), refusals[0])
	if err != nil || item != card.ID || pending {
		t.Fatalf("PendingAdoption of the withdrawn card = %s %t, %v; want %s not pending", item, pending, err, card.ID)
	}
}

func TestImageUpkeepWithdrawalKeepsADecisionThatLandsAfterItsRead(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	card, _ := h.onlyCard()
	clock := h.upkeep.Now
	decided := false
	h.upkeep.Now = func() time.Time {
		if !decided {
			decided = true
			h.decide(card, domain.ActionDecline)
		}
		return clock()
	}
	if err := h.upkeep.withdrawAdoptions(context.Background(), nil); err != nil {
		t.Fatalf("withdraw after a decision landed: %v", err)
	}
	if !decided {
		t.Fatal("the withdrawal never read its clock between its read and its write")
	}
	if got, _ := h.onlyCard(); got.Status != domain.StatusDismissed {
		t.Fatalf("card status = %s, want the operator's dismissal kept", got.Status)
	}
}

func TestPendingAdoptionFindsEachRefusalsOwnCard(t *testing.T) {
	t.Parallel()
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionThirdRecipe})
	cards := h.cards()
	refusals := h.refusals()
	if len(cards) != 2 || len(refusals) != 2 {
		t.Fatalf("cards = %d, refusals = %d; want two of each", len(cards), len(refusals))
	}
	cardOf := map[domain.Digest]domain.AttentionItem{}
	if err := h.st.Read(context.Background(), func(tx *store.ReadTx) error {
		for _, card := range cards {
			instance, _, err := tx.ProposalForItem(context.Background(), card.ID)
			if err != nil {
				return err
			}
			cardOf[instance.Proposal.AdoptionProposal.RefusalRecordID] = card
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, refusal := range refusals {
		card, ok := cardOf[refusal.ID]
		if !ok {
			t.Fatalf("no card answers refusal %s", refusal.ID)
		}
		item, pending, err := h.upkeep.PendingAdoption(context.Background(), refusal)
		if err != nil || item != card.ID || pending != (card.Status == domain.StatusOpen) {
			t.Fatalf("PendingAdoption(%s) = %s %t, %v; want its own card %s (%s)", refusal.ID, item, pending, err, card.ID, card.Status)
		}
	}
}

const (
	adoptionPackageSwift = "// swift-tools-version: 6.1\nimport PackageDescription\n\n" +
		"let package = Package(name: \"App\", dependencies: [\n" +
		"\t.package(url: \"https://github.com/apple/swift-collections\", from: \"1.1.0\"),\n])\n"
	adoptionPackageResolved = `{"pins":[{"identity":"swift-collections","kind":"remoteSourceControl",` +
		`"location":"https://github.com/apple/swift-collections","state":` +
		`{"revision":"671108c96644956dddcd89dd59c203dcdb36cec7","version":"1.1.4"}}],"version":3}`
	adoptionCommentedSwift = adoptionPackageSwift + "// The package's one dependency.\n"
	adoptionGoMod          = "module example.test/app\n\ngo 1.26\n\nrequire github.com/google/uuid v1.6.0\n"
	adoptionGoSum          = "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\n" +
		"github.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n"
)

func newSwiftAdoptionHarness(t *testing.T, toolchain domain.ProjectToolchain) *adoptionHarness {
	t.Helper()
	files := map[string]string{
		"app/Package.swift": adoptionPackageSwift, "app/Package.resolved": adoptionPackageResolved,
		"app/Sources/App/App.swift": "public let app = 1\n", verify.DefaultRecipePath: upkeepRecipe,
	}
	environment := &domain.ProjectImageEnvironment{
		Toolchain: toolchain, SwiftPackageDir: "app",
		PackageSwiftSHA256:    upkeepSHA256(adoptionPackageSwift),
		PackageResolvedSHA256: upkeepSHA256(adoptionPackageResolved),
	}
	if toolchain == domain.ProjectToolchainGoSwift {
		files["go.mod"], files["go.sum"], files["main.go"] = adoptionGoMod, adoptionGoSum, "package main\n"
		environment.GoModSHA256, environment.GoSumSHA256 = upkeepSHA256(adoptionGoMod), upkeepSHA256(adoptionGoSum)
	}
	h, _ := newAdoptionHarnessFrom(t, upkeepRegistrySet,
		func(repo upkeepRepo) string { return repo.commit(files) }, environment)
	h.builder.toolchain = toolchain
	return h
}

func swiftAdoptionOf(packageSwift, packageResolved string) domain.SwiftManifestAdoption {
	return domain.SwiftManifestAdoption{
		PackageDir: "app", PackageSwiftSHA256: upkeepSHA256(packageSwift),
		PackageResolvedSHA256: upkeepSHA256(packageResolved),
	}
}

func TestImageUpkeepAdoptsAChangedSwiftManifest(t *testing.T) {
	t.Parallel()
	for _, toolchain := range []domain.ProjectToolchain{domain.ProjectToolchainSwift, domain.ProjectToolchainGoSwift} {
		t.Run(string(toolchain), func(t *testing.T) {
			t.Parallel()
			h := newSwiftAdoptionHarness(t, toolchain)
			built := h.pointer()
			tip := h.advanceTip(map[string]string{"app/Package.swift": adoptionCommentedSwift})

			refusals := h.refusals()
			if len(refusals) != 1 || refusals[0].Class != domain.ImageUpkeepRefusalSwiftPackageDelta {
				t.Fatalf("refusals = %+v, want one swift_package_delta", refusals)
			}
			card, params := h.onlyCard()
			want := swiftAdoptionOf(adoptionCommentedSwift, adoptionPackageResolved)
			if card.Status != domain.StatusOpen || params.RefusalRecordID != refusals[0].ID ||
				params.SwiftManifests == nil || *params.SwiftManifests != want ||
				params.RecipeDigest != nil || len(params.RegistryAuthorities) != 0 {
				t.Fatalf("card %s %#v, want an open card for the tip's Swift manifests %#v", card.Status, params, want)
			}
			if h.pointer().ID != built.ID {
				t.Fatal("the refused pass moved the pointer")
			}
			if hold := h.pending(); hold == nil || hold.ProposalItemID == nil || *hold.ProposalItemID != card.ID {
				t.Fatalf("hold before approve = %#v, want the adoption card", hold)
			}

			h.decide(card, domain.ActionApprove)
			if err := h.upkeep.RunAll(context.Background()); err != nil {
				t.Fatalf("RunAll after approve: %v", err)
			}
			pointed := h.pointer()
			if pointed.CommitSHA != tip || pointed.Environment.PackageSwiftSHA256 != want.PackageSwiftSHA256 ||
				pointed.RecipeDigest != built.RecipeDigest {
				t.Fatalf("pointer = %s with %+v, want the image rebuilt at %s", pointed.CommitSHA, pointed.Environment, tip)
			}
			request := h.builder.requests[len(h.builder.requests)-1]
			if string(request.Recipe) != upkeepRecipe || !strings.HasPrefix(request.RefTag, "rebuild-") ||
				request.SwiftPackageDir != "app" {
				t.Fatalf("build request recipe %q tag %q dir %q, want the image's recipe under a rebuild- tag",
					request.Recipe, request.RefTag, request.SwiftPackageDir)
			}
			if hold := h.pending(); hold != nil {
				t.Fatalf("hold after the new image = %#v, want none", hold)
			}
		})
	}
}

func TestImageUpkeepDeclinedSwiftCardAdmitsNoImage(t *testing.T) {
	t.Parallel()
	h := newSwiftAdoptionHarness(t, domain.ProjectToolchainSwift)
	built := h.pointer()
	h.advanceTip(map[string]string{"app/Package.swift": adoptionCommentedSwift})
	card, _ := h.onlyCard()
	h.decide(card, domain.ActionDecline)
	if err := h.upkeep.RunAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pointed := h.pointer(); pointed.ID != built.ID || len(h.builder.requests) != 0 {
		t.Fatalf("pointer = %s after %d builds, want %s with none", pointed.CommitSHA, len(h.builder.requests), built.CommitSHA)
	}
	if refusals := h.refusals(); len(refusals) != 1 || refusals[0].Class != domain.ImageUpkeepRefusalSwiftPackageDelta {
		t.Fatalf("refusals after decline = %+v, want the swift_package_delta refusal standing", refusals)
	}
	if hold := h.pending(); hold != nil {
		t.Fatalf("hold after decline = %#v, want none", hold)
	}
}

func TestImageUpkeepRaisesNoCardForASwiftInputNoImageServes(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(upkeepRepo) string{
		"a mirrors file": func(repo upkeepRepo) string {
			return repo.commit(map[string]string{
				"app/Package.swift": adoptionCommentedSwift, "app/.swiftpm/configuration/mirrors.json": "{}",
			})
		},
		"a version-specific manifest": func(repo upkeepRepo) string {
			return repo.commit(map[string]string{
				"app/Package.swift": adoptionCommentedSwift, "app/Package@swift-6.0.swift": adoptionPackageSwift,
			})
		},
		"a version 1 Package.resolved": func(repo upkeepRepo) string {
			return repo.commit(map[string]string{
				"app/Package.resolved": strings.Replace(adoptionPackageResolved, `"version":3`, `"version":1`, 1),
			})
		},
		"a non-remote pin": func(repo upkeepRepo) string {
			return repo.commit(map[string]string{
				"app/Package.resolved": strings.Replace(adoptionPackageResolved, "remoteSourceControl", "localSourceControl", 1),
			})
		},
		"an unreadable Package.swift": func(repo upkeepRepo) string {
			if err := os.Remove(filepath.Join(repo.dir, "app", "Package.swift")); err != nil {
				repo.t.Fatal(err)
			}
			if err := os.Symlink("../outside.swift", filepath.Join(repo.dir, "app", "Package.swift")); err != nil {
				repo.t.Fatal(err)
			}
			return repo.commit(nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSwiftAdoptionHarness(t, domain.ProjectToolchainSwift)
			tip := change(h.repo)
			h.observeTip(tip)
			if err := h.upkeep.RunAll(context.Background()); err != nil {
				t.Fatal(err)
			}
			if refusals := h.refusals(); len(refusals) != 1 ||
				refusals[0].Class != domain.ImageUpkeepRefusalSwiftPackageDelta {
				t.Fatalf("refusals = %+v, want one swift_package_delta", refusals)
			}
			if cards := h.cards(); len(cards) != 0 {
				t.Fatalf("adoption cards = %d, want 0", len(cards))
			}
		})
	}
}

func TestImageUpkeepHonorsAnAdoptedSwiftPairOnLaterTips(t *testing.T) {
	t.Parallel()
	h := newSwiftAdoptionHarness(t, domain.ProjectToolchainSwift)
	h.advanceTip(map[string]string{"app/Package.swift": adoptionCommentedSwift})
	card, _ := h.onlyCard()
	h.decide(card, domain.ActionApprove)

	later := h.advanceTip(map[string]string{"app/Sources/App/App.swift": "public let app = 2\n"})
	if pointed := h.pointer(); pointed.CommitSHA != later {
		t.Fatalf("pointer = %s, want the image rebuilt at the later tip %s", pointed.CommitSHA, later)
	}
	if cards := h.cards(); len(cards) != 1 {
		t.Fatalf("adoption cards after a tip with the adopted manifests = %d, want 1", len(cards))
	}

	other := adoptionPackageSwift + "// Another edit.\n"
	h.advanceTip(map[string]string{"app/Package.swift": other})
	cards := h.cards()
	if len(cards) != 2 {
		t.Fatalf("adoption cards after other manifests = %d, want 2", len(cards))
	}
	if hold := h.pending(); hold == nil || hold.ProposalItemID == nil || *hold.ProposalItemID == card.ID {
		t.Fatalf("hold = %#v, want a new card for the other manifests", hold)
	}
}

func TestImageUpkeepLeavesAnAdoptedSwiftPairOffALaterRecipeCard(t *testing.T) {
	t.Parallel()
	h := newSwiftAdoptionHarness(t, domain.ProjectToolchainSwift)
	h.advanceTip(map[string]string{"app/Package.swift": adoptionCommentedSwift})
	card, _ := h.onlyCard()
	h.decide(card, domain.ActionApprove)

	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	cards := h.cards()
	if len(cards) != 2 {
		t.Fatalf("adoption cards after a recipe change beside the adopted manifests = %d, want 2", len(cards))
	}
	hold := h.pending()
	if hold == nil || hold.ProposalItemID == nil || *hold.ProposalItemID == card.ID {
		t.Fatalf("hold = %#v, want the recipe card", hold)
	}
	params := h.cardParams(*hold.ProposalItemID)
	if params.RecipeDigest == nil || params.SwiftManifests != nil {
		t.Fatalf("card %#v, want the recipe alone", params)
	}
}

func TestImageUpkeepAdoptsASwiftManifestAndRecipeOnOneCard(t *testing.T) {
	t.Parallel()
	h := newSwiftAdoptionHarness(t, domain.ProjectToolchainGoSwift)
	tip := h.advanceTip(map[string]string{
		"app/Package.swift": adoptionCommentedSwift, verify.DefaultRecipePath: adoptionOtherRecipe,
	})
	adopted := verify.RecipeDigest([]byte(adoptionOtherRecipe))
	card, params := h.onlyCard()
	if params.RecipeDigest == nil || *params.RecipeDigest != adopted || params.SwiftManifests == nil ||
		*params.SwiftManifests != swiftAdoptionOf(adoptionCommentedSwift, adoptionPackageResolved) {
		t.Fatalf("card %#v, want the recipe and the Swift manifests", params)
	}
	h.decide(card, domain.ActionApprove)
	if err := h.upkeep.RunAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pointed := h.pointer(); pointed.CommitSHA != tip || pointed.RecipeDigest != adopted {
		t.Fatalf("pointer = %s with recipe %s, want %s with %s", pointed.CommitSHA, pointed.RecipeDigest, tip, adopted)
	}
	if request := h.builder.requests[len(h.builder.requests)-1]; !strings.HasPrefix(request.RefTag, "adopt-") {
		t.Fatalf("build request tag %q, want an adopt- tag", request.RefTag)
	}
}
