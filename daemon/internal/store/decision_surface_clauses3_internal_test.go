package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
)

func TestSurfaceWhoseSubjectNoLongerDerivesFromItsItemIsRefusedOnReadAndWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-derived")
	putItem(t, ctx, st, &item)
	_, digestBefore, _ := rawSurfaceRow(t, ctx, st.db, item.ID)
	if _, err := st.db.ExecContext(ctx, `UPDATE attention_decision_surfaces
		SET body = json_set(body, '$.subject.task_id', 'task-other') WHERE item_id = ?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, digestAfter, _ := rawSurfaceRow(t, ctx, st.db, item.ID); digestAfter != digestBefore {
		t.Fatalf("surface digest moved from %s to %s", digestBefore, digestAfter)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, item.ID)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read of an item whose stored surface subject differs = %v, want errRowInconsistent", err)
	}
	next := item
	next.ItemVersion++
	next.Status = domain.StatusDismissed
	next = domaintest.MustConclude(next)
	err = st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, next) })
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("write over an item whose stored surface subject differs = %v, want errRowInconsistent", err)
	}
}
