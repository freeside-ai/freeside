package store_test

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestPublicationAuthoringListBreaksATimeTieByContentDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	seedPubRunAndArtifacts(t, ctx, s)
	normal := newPubAuthoring(t, "run-1", domain.SensitivityNormal, pubAuthoringTime)
	high := newPubAuthoring(t, "run-1", domain.SensitivityHigh, pubAuthoringTime)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutPublicationAuthoring(ctx, normal); err != nil {
			return err
		}
		return tx.PutPublicationAuthoring(ctx, high)
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		list, err := tx.ListPublicationAuthoringsForRun(ctx, "run-1")
		if err != nil {
			return err
		}
		if len(list) != 2 || list[0].Digest >= list[1].Digest {
			t.Fatalf("same-time list = %d entries, not ascending by digest: %v", len(list), list)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}
