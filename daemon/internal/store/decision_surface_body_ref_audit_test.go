package store

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDecisionSurfaceGateBindsItemBodyRefToRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	foreignHead := decisionSurfaceItem(t, "item-1")
	foreignHead.PRHeadSHA = "deadbeef"
	foreignSurface, err := domain.NewDecisionSurface(foreignHead)
	if err != nil {
		t.Fatal(err)
	}

	for name, tamper := range map[string]struct {
		sql  string
		args []any
	}{
		"persisted item carries the zero ref": {
			sql: `UPDATE attention_items
				SET body = json_set(body, '$.decision_surface', json_object('epoch', 0, 'digest', '')) WHERE id = ?`,
		},
		"persisted item chooses another epoch": {
			sql: `UPDATE attention_items
				SET body = json_set(body, '$.decision_surface', json_object('epoch', 2, 'digest', ?)) WHERE id = ?`,
			args: []any{string(foreignSurface.Digest)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := openTestStore(t)
			item := decisionSurfaceItem(t, "item-1")
			putItem(t, ctx, st, &item)
			if _, err := st.db.ExecContext(ctx, tamper.sql, append(tamper.args, item.ID)...); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetAttentionItem(ctx, item.ID)
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("get after %s = %v, want %v", name, err, errRowInconsistent)
			}
			err = st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetAttentionItemRecord(ctx, item.ID)
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("record get after %s = %v, want %v", name, err, errRowInconsistent)
			}
		})
	}
}
