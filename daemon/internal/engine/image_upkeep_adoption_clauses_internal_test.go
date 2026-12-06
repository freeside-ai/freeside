package engine

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestImageUpkeepWithdrawsEveryOpenCardInItsProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const second domain.ProjectID = "proj-second"
	h, _ := newAdoptionHarness(t, upkeepRegistrySet)
	project, err := domain.NewProject(second, "owner/repo", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.Write(ctx, func(tx *store.WriteTx) error { return tx.RegisterProject(ctx, project) }); err != nil {
		t.Fatal(err)
	}
	cardsIn := func(project domain.ProjectID) []domain.AttentionItem {
		t.Helper()
		var items []domain.AttentionItem
		if err := h.st.Read(ctx, func(tx *store.ReadTx) error {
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
				items = append(items, item)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return items
	}

	h.upkeep.Projects = []domain.ProjectID{adoptionProject}
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionOtherRecipe})
	h.upkeep.Projects = []domain.ProjectID{second}
	h.advanceTip(map[string]string{verify.DefaultRecipePath: adoptionThirdRecipe})
	first, other := cardsIn(adoptionProject), cardsIn(second)
	if len(first) != 1 || len(other) != 1 ||
		first[0].Status != domain.StatusOpen || other[0].Status != domain.StatusOpen {
		t.Fatalf("cards before settling = %d in %s, %d in %s; want one open card in each",
			len(first), adoptionProject, len(other), second)
	}

	h.upkeep.Projects = []domain.ProjectID{adoptionProject, second}
	h.advanceTip(map[string]string{verify.DefaultRecipePath: upkeepRecipe})
	for _, project := range []domain.ProjectID{adoptionProject, second} {
		for _, card := range cardsIn(project) {
			if card.Status != domain.StatusSuperseded {
				t.Fatalf("card %s in %s status = %s after the tip settled, want superseded",
					card.ID, project, card.Status)
			}
		}
	}
}
