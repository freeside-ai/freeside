package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDecisionSurfaceAccessorAuthenticatesTheRowOnlyAgainstItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-1")
	putItem(t, ctx, st, &item)
	honest := readSurface(t, ctx, st, item.ID)
	honestBody, err := encode(honest)
	if err != nil {
		t.Fatal(err)
	}
	read := func() (domain.DecisionSurface, error) {
		var surface domain.DecisionSurface
		err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			surface, err = tx.DecisionSurface(ctx, item.ID)
			return err
		})
		return surface, err
	}
	set := func(epoch int, digest domain.Digest, body string) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx,
			`UPDATE attention_decision_surfaces SET epoch = ?, digest = ?, body = ? WHERE item_id = ?`,
			epoch, digest, body, item.ID); err != nil {
			t.Fatal(err)
		}
	}

	set(honest.Epoch+1, honest.Digest, honestBody)
	if _, err := read(); !errors.Is(err, errRowInconsistent) {
		t.Errorf("epoch column diverging from the body: %v, want errRowInconsistent", err)
	}
	set(honest.Epoch, "sha256:forged", honestBody)
	if _, err := read(); !errors.Is(err, errRowInconsistent) {
		t.Errorf("digest column diverging from the body: %v, want errRowInconsistent", err)
	}

	foreignHead := item
	foreignHead.PRHeadSHA = "deadbeef"
	foreign, err := domain.NewDecisionSurface(foreignHead)
	if err != nil {
		t.Fatal(err)
	}
	foreignBody, err := encode(foreign)
	if err != nil {
		t.Fatal(err)
	}
	set(foreign.Epoch, foreign.Digest, foreignBody)
	got, err := read()
	if err != nil {
		t.Fatalf("self-consistent row describing another surface: %v, want it read", err)
	}
	if got.Digest != foreign.Digest || got.PRHeadSHA != "deadbeef" {
		t.Fatalf("accessor returned %+v, want the stored row %+v", got, foreign)
	}
}
