package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func forgedEligibleArtifact() domain.Artifact {
	return domain.Artifact{
		ID: "art-forged", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:forged",
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-1",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            "cafebabe",
			VerificationRecipeDigest: ptrDigest("sha256:unapproved-recipe"),
			SensitivityClass:         domain.SensitivityNormal,
		},
		PublishEligible: true,
		Metadata:        runMeta(),
	}
}

func ptrDigest(d domain.Digest) *domain.Digest { return &d }

func TestPutArtifactRejectsForgedPublishEligible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutArtifact(ctx, forgedEligibleArtifact())
	})
	if !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("PutArtifact error = %v, want ErrPublishEligibleInconsistent", err)
	}

	f := newFixtures(t)
	closed := openStore(t, store.Options{})
	err = closed.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, f.artifact) })
	if !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("PutArtifact under empty policy error = %v, want ErrPublishEligibleInconsistent", err)
	}
}

func TestPutArtifactAllowsLegalNonEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	agentArt := domain.Artifact{
		ID: "art-agent", Type: domain.ArtifactKindImage, Digest: "sha256:img",
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: "inv-1",
			HeadBinding: domain.HeadBound, SourceHeadSHA: "cafebabe", SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, agentArt) }); err != nil {
		t.Fatalf("legal non-evidence artifact rejected: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetArtifact(ctx, "art-agent")
		return err
	}); err != nil {
		t.Fatalf("GetArtifact of legal non-evidence artifact: %v", err)
	}
}

func TestHeadIndependentEvidenceRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)
	recipe := fixtureRecipe

	indep, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-lic", Type: domain.ArtifactKindLicenseScan, Digest: "sha256:lic",
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-1",
			HeadBinding:              domain.HeadIndependent,
			VerificationRecipeDigest: &recipe,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, approvedFixtureRecipes())
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}

	runID := domain.RunID("run-1")
	convID := domain.ConversationID("conv-1")
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-indep", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "head-independent evidence survives remediation",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionReturnToAgent, domain.ActionDismiss},
		EvidenceSnapshot:  []domain.Artifact{indep},
		PRHeadSHA:         "head-remediation",
		PRReference:       &domain.PRReference{Repo: "owner/repo", Number: 123},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		ConversationID:    &convID, Status: domain.StatusOpen,
	}, approvedFixtureRecipes())
	if err != nil {
		t.Fatalf("NewAttentionItem with head-independent evidence: %v", err)
	}

	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		if err := storetest.BindSubject(ctx, tx, &item); err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatalf("persist item with head-independent evidence: %v", err)
	}

	var got domain.AttentionItem
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetAttentionItem(ctx, item.ID)
		return err
	}); err != nil {
		t.Fatalf("GetAttentionItem: %v", err)
	}
	if len(got.EvidenceSnapshot) != 1 || got.EvidenceSnapshot[0].Provenance.HeadBinding != domain.HeadIndependent {
		t.Fatalf("reconstructed evidence lost its head_independent binding: %+v", got.EvidenceSnapshot)
	}
	if got.EvidenceSnapshot[0].Provenance.SourceHeadSHA != "" {
		t.Errorf("head-independent evidence gained a source head: %q", got.EvidenceSnapshot[0].Provenance.SourceHeadSHA)
	}
}

func TestGetArtifactRejectsUnapprovedRecipe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	f := newFixtures(t)

	approving := openStoreAt(t, path, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	if err := approving.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, f.artifact) }); err != nil {
		t.Fatalf("seed eligible artifact: %v", err)
	}
	if err := approving.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	closed := openStoreAt(t, path, store.Options{})
	err := closed.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetArtifact(ctx, f.artifact.ID)
		return err
	})
	if !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("GetArtifact under empty policy error = %v, want ErrPublishEligibleInconsistent", err)
	}
}

func TestPutArtifactIdenticalReplayIsGatedUnderCurrentPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	f := newFixtures(t)

	approving := openStoreAt(t, path, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	if err := approving.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, f.artifact) }); err != nil {
		t.Fatalf("seed eligible artifact: %v", err)
	}
	if err := approving.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	closed := openStoreAt(t, path, store.Options{})
	err := closed.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, f.artifact) })
	if !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("identical replay under empty policy error = %v, want ErrPublishEligibleInconsistent", err)
	}
}

func TestPutAttentionItemRejectsUnapprovedEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)
	s := openStore(t, store.Options{})
	err := s.Write(ctx, func(tx *store.WriteTx) error { return f.putItem(ctx, tx) })
	if !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("PutAttentionItem under empty policy error = %v, want ErrUnapprovedRecipe", err)
	}
}

func TestGetAttentionItemRejectsUnapprovedEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	f := newFixtures(t)

	approving := openStoreAt(t, path, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	err := approving.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		return f.putItem(ctx, tx)
	})
	if err != nil {
		t.Fatalf("seed item with evidence: %v", err)
	}
	if err := approving.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	closed := openStoreAt(t, path, store.Options{})
	err = closed.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, f.item.ID)
		return err
	})
	if !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("GetAttentionItem under empty policy error = %v, want ErrUnapprovedRecipe", err)
	}
	var historical domain.AttentionItem
	if err := closed.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		historical, err = tx.GetAttentionItemRecord(ctx, f.item.ID)
		return err
	}); err != nil {
		t.Fatalf("GetAttentionItemRecord under empty policy: %v", err)
	}
	if historical.ID != f.item.ID || len(historical.EvidenceSnapshot) != 1 ||
		historical.EvidenceSnapshot[0].Digest != f.item.EvidenceSnapshot[0].Digest {
		t.Fatalf("historical attention record = %#v", historical)
	}
}
