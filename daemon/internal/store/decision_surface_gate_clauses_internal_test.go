package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
)

func TestDecisionSurfaceRefusesAnEpochOnlyTheSurfaceRowChose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-1")
	putItem(t, ctx, st, &item)
	chosen := readSurface(t, ctx, st, item.ID)
	chosen.Epoch = 2
	digest, err := chosen.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	chosen.Digest = digest
	body, err := encode(chosen)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE attention_decision_surfaces SET epoch = ?, digest = ?, body = ?
		WHERE item_id = ?`, chosen.Epoch, string(chosen.Digest), body, item.ID); err != nil {
		t.Fatal(err)
	}
	if got := readSurface(t, ctx, st, item.ID); got.Epoch != 2 {
		t.Fatalf("planted surface epoch = %d, want a self-consistent epoch 2", got.Epoch)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, item.ID)
		return err
	}); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read under a surface-chosen epoch = %v, want row inconsistency", err)
	}
	next := item
	next.ItemVersion = 2
	next.Status = domain.StatusDismissed
	next = domaintest.MustConclude(next)
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, next) }); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("put under a surface-chosen epoch = %v, want row inconsistency", err)
	}
}
