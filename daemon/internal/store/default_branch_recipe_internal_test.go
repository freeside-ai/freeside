package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestCheckProofAndArtifactAcceptARecordedDefaultBranchRecipeWhileServed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	sets, err := resolveTrustedRequirementSets(fx.s.verificationFloorRegistryGeneration, readinessFixtureSets())
	if err != nil {
		t.Fatal(err)
	}
	fx.s.requirementSets = sets

	_, resolution, _, _, _ := storeReadinessFixture(t)
	proof, err := domain.NewCheckProof(resolution, "head", nil, adoptedRecipe)
	if err != nil {
		t.Fatal(err)
	}
	artifact := adoptedEvidence(t)
	firstCommit := strings.Repeat("1", 40)
	laterCommit := strings.Repeat("2", 40)

	recordProof := func() error {
		return fx.s.WriteInternal(ctx, func(tx *InternalTx) error {
			if err := tx.RecordRequirementResolution(ctx, resolution); err != nil {
				return err
			}
			return tx.RecordCheckProof(ctx, proof)
		})
	}
	putArtifact := func() error {
		return fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutArtifact(ctx, artifact) })
	}

	if err := recordProof(); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("proof before recording = %v, want ErrUnapprovedRecipe", err)
	}
	if err := putArtifact(); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("artifact before recording = %v, want ErrPublishEligibleInconsistent", err)
	}

	first := domain.DefaultBranchRecipe{
		RepositoryID: adoptingRepositoryID, Branch: "main", RecipeDigest: adoptedRecipe,
		CommitSHA: firstCommit, ObservedAt: adoptionAt,
	}
	if err := fx.s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordDefaultBranchRecipe(ctx, first)
	}); err != nil {
		t.Fatal(err)
	}
	if err := recordProof(); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("proof for unserved branch = %v, want ErrUnapprovedRecipe", err)
	}

	setBranch := func(branch string) {
		t.Helper()
		value, err := json.Marshal(domain.ProjectRepositorySettings{
			Repo: "owner/repo", RepositoryID: adoptingRepositoryID, BaseRef: branch,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := fx.s.Write(ctx, func(tx *WriteTx) error {
			_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
				ProjectID: adoptingProjectID, Section: domain.ProjectSectionRepository,
				Value: value, SetBy: "cli:operator",
			}, adoptionAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setBranch("main")

	if err := recordProof(); err != nil {
		t.Fatalf("proof under recorded default-branch recipe: %v", err)
	}
	if err := putArtifact(); err != nil {
		t.Fatalf("artifact under recorded default-branch recipe: %v", err)
	}

	duplicate := first
	duplicate.CommitSHA = laterCommit
	duplicate.ObservedAt = adoptionAt.Add(time.Hour)
	if err := fx.s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordDefaultBranchRecipe(ctx, duplicate)
	}); err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		records, err := tx.ListDefaultBranchRecipes(ctx, adoptingRepositoryID, "main")
		if err != nil {
			return err
		}
		if len(records) != 1 || records[0].CommitSHA != firstCommit || !records[0].ObservedAt.Equal(adoptionAt) {
			t.Fatalf("recorded default-branch recipes = %+v, want the first commit %s at %s",
				records, firstCommit, adoptionAt)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	readArtifact := func(tx *ReadTx) error {
		_, err := tx.GetArtifact(ctx, artifact.ID)
		return err
	}
	if err := fx.s.ReadWithRecipeScope(ctx, nil, readArtifact); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("empty recipe scope = %v, want ErrPublishEligibleInconsistent", err)
	}
	if err := fx.s.ReadWithRecipeScope(ctx, []domain.Digest{adoptedRecipe}, readArtifact); err != nil {
		t.Fatalf("recipe scope naming recorded recipe: %v", err)
	}

	setBranch("trunk")
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetCheckProof(ctx, proof.Digest)
		return err
	}); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("GetCheckProof after branch moves away = %v, want ErrUnapprovedRecipe", err)
	}
	if err := fx.s.Read(ctx, readArtifact); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("GetArtifact after branch moves away = %v, want ErrPublishEligibleInconsistent", err)
	}
}

func TestFlagServedBranchesCountDefaultBranchRecipes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "store.db"), Options{
		ServedBranches: []ServedBranch{{RepositoryID: adoptingRepositoryID, Branch: "main"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	otherRecipe := domain.Digest("sha256:" + strings.Repeat("b", 64))
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.RecordDefaultBranchRecipe(ctx, domain.DefaultBranchRecipe{
			RepositoryID: adoptingRepositoryID, Branch: "main", RecipeDigest: adoptedRecipe,
			CommitSHA: strings.Repeat("1", 40), ObservedAt: adoptionAt,
		}); err != nil {
			return err
		}
		return tx.RecordDefaultBranchRecipe(ctx, domain.DefaultBranchRecipe{
			RepositoryID: adoptingRepositoryID, Branch: "other", RecipeDigest: otherRecipe,
			CommitSHA: strings.Repeat("2", 40), ObservedAt: adoptionAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	artifact := adoptedEvidence(t)
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutArtifact(ctx, artifact) }); err != nil {
		t.Fatalf("PutArtifact under flag-served default-branch recipe: %v", err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		recipes, err := tx.storeRecipeSet(ctx)
		if err != nil {
			return err
		}
		if !recipes[adoptedRecipe] {
			t.Errorf("served branch recipe %s missing from storeRecipeSet", adoptedRecipe)
		}
		if recipes[otherRecipe] {
			t.Errorf("unserved branch recipe %s counted in storeRecipeSet", otherRecipe)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
