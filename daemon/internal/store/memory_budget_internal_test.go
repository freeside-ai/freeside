package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func readMemoryBudget(t *testing.T, st *Store) (int, bool) {
	t.Helper()
	var (
		budgetMiB int
		recorded  bool
	)
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		var err error
		budgetMiB, recorded, err = tx.MemoryBudget(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return budgetMiB, recorded
}

func recordMemoryBudget(st *Store, ctx context.Context, budgetMiB int) error {
	return st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordMemoryBudget(ctx, budgetMiB, slotAt)
	})
}

func TestMemoryBudgetRecordsAndReplaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openSlotStore(t)
	if _, recorded := readMemoryBudget(t, st); recorded {
		t.Fatal("a fresh store has a recorded budget")
	}
	for _, budgetMiB := range []int{8192, 4096} {
		if err := recordMemoryBudget(st, ctx, budgetMiB); err != nil {
			t.Fatal(err)
		}
		if got, recorded := readMemoryBudget(t, st); !recorded || got != budgetMiB {
			t.Fatalf("budget = %d, %t; want %d", got, recorded, budgetMiB)
		}
	}
	for _, budgetMiB := range []int{0, -1} {
		if err := recordMemoryBudget(st, ctx, budgetMiB); !errors.Is(err, domain.ErrNonPositive) {
			t.Fatalf("record %d MiB = %v, want %v", budgetMiB, err, domain.ErrNonPositive)
		}
	}
	if got, _ := readMemoryBudget(t, st); got != 4096 {
		t.Fatalf("budget after refusals = %d, want 4096", got)
	}
}
