package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestApprovedProductionAttemptRefusesAnotherApprovedDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	initial := initialProductionAttempt()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutProductionAttempt(ctx, initial); err != nil {
			return err
		}
		_, err := tx.ApproveProductionAttempt(ctx, initial.CampaignID, 1, "sha256:approved")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.ApproveProductionAttempt(ctx, initial.CampaignID, 1, "sha256:rewritten")
		return err
	})
	if !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("approving an approved attempt with another digest = %v, want %v", err, store.ErrImmutableConflict)
	}
	var got domain.ProductionAttempt
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetProductionAttempt(ctx, initial.CampaignID, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got.ApprovedSpecDigest != "sha256:approved" {
		t.Fatalf("approved digest after a refused rewrite = %q, want sha256:approved", got.ApprovedSpecDigest)
	}
}
