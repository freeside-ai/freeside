package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProjectRecipeSetAfterOpenReadsEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	artifact := adoptedEvidence(t)
	put := func() error {
		return fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutArtifact(ctx, artifact) })
	}
	if err := put(); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("PutArtifact before any project approves the recipe = %v, want ErrPublishEligibleInconsistent", err)
	}

	value, err := json.Marshal(adoptedRecipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: otherProjectID, Section: domain.ProjectSectionApprovedRecipe,
			Value: value, SetBy: "cli:operator",
		}, adoptionAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := put(); err != nil {
		t.Fatalf("PutArtifact after a project approves the recipe: %v", err)
	}
	read := func(tx *ReadTx) error {
		_, err := tx.GetArtifact(ctx, artifact.ID)
		return err
	}
	if err := fx.s.Read(ctx, read); err != nil {
		t.Fatalf("GetArtifact after a project approves the recipe: %v", err)
	}
	item := evidenceItem(t, adoptingProjectID, artifact)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, item) }); err != nil {
		t.Fatalf("item of another project: %v", err)
	}

	if err := fx.s.ReadWithRecipeScope(ctx, nil, read); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("empty scope = %v, want ErrPublishEligibleInconsistent", err)
	}
	if err := fx.s.ReadWithRecipeScope(ctx, []domain.Digest{adoptedRecipe}, read); err != nil {
		t.Fatalf("scope naming the project's recipe: %v", err)
	}
}

func TestProjectRecipeAppendResetsTheRecipesThisTransactionRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	artifact := adoptedEvidence(t)
	value, err := json.Marshal(adoptedRecipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutArtifact(ctx, artifact); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
			t.Errorf("PutArtifact before the append = %v, want ErrPublishEligibleInconsistent", err)
		}
		if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: otherProjectID, Section: domain.ProjectSectionApprovedRecipe,
			Value: value, SetBy: "cli:operator",
		}, adoptionAt); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			t.Errorf("PutArtifact after the append in the same transaction: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectRecipeOfADisabledProjectStillReadsEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	artifact := adoptedEvidence(t)
	value, err := json.Marshal(adoptedRecipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		for _, in := range []domain.ProjectSettingsInput{
			{ProjectID: otherProjectID, Section: domain.ProjectSectionApprovedRecipe, Value: value, SetBy: "cli:operator"},
			{ProjectID: otherProjectID, Section: domain.ProjectSectionEnabled, Value: json.RawMessage(`{"enabled":false}`), SetBy: "cli:operator"},
		} {
			if _, err := tx.AppendProjectSettingsRevision(ctx, in, adoptionAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutArtifact(ctx, artifact) }); err != nil {
		t.Fatalf("PutArtifact under a disabled project's recipe: %v", err)
	}
}

func TestRetainedRecipeKeepsReplacedEvidenceReadable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	artifact := adoptedEvidence(t)
	item := evidenceItem(t, adoptingProjectID, artifact)
	set := func(section domain.ProjectSettingsSection, value any) {
		t.Helper()
		var raw json.RawMessage
		if value != nil {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			raw = encoded
		}
		if err := fx.s.Write(ctx, func(tx *WriteTx) error {
			_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
				ProjectID: adoptingProjectID, Section: section, Value: raw, SetBy: "cli:operator",
			}, adoptionAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() error {
		return fx.s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListAttentionItems(ctx)
			return err
		})
	}
	rewrite := func() error {
		return fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, item) })
	}

	set(domain.ProjectSectionApprovedRecipe, adoptedRecipe)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
	}
	set(domain.ProjectSectionApprovedRecipe, domain.Digest("sha256:"+strings.Repeat("d", 64)))
	if err := list(); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("ListAttentionItems after the recipe moves = %v, want ErrUnapprovedRecipe", err)
	}
	if err := rewrite(); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("PutAttentionItem after the recipe moves = %v, want ErrUnapprovedRecipe", err)
	}

	set(domain.ProjectSectionRetainedRecipes, []domain.Digest{adoptedRecipe})
	if err := list(); err != nil {
		t.Fatalf("ListAttentionItems with the replaced recipe retained: %v", err)
	}
	if err := rewrite(); err != nil {
		t.Fatalf("PutAttentionItem with the replaced recipe retained: %v", err)
	}

	set(domain.ProjectSectionRetainedRecipes, nil)
	if err := list(); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("ListAttentionItems after retained_recipes clears = %v, want ErrUnapprovedRecipe", err)
	}
}
