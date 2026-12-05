package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestHandoffConflictReadReprovesFirstPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedHandoffConflict(t, nil)
	if err := f.record(f.authority); err != nil {
		t.Fatal(err)
	}
	read := func() error {
		return f.st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID())
			return err
		})
	}
	if err := read(); err != nil {
		t.Fatalf("first publication read: %v", err)
	}
	update := f.authority
	update.FirstPublication = false
	rewritten, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.st.db.ExecContext(ctx, `UPDATE outbox SET payload = ?, payload_digest = ?
		WHERE idempotency_key = ?`, rewritten, contentaddr.Sum(rewritten), f.authority.Key())
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		t.Fatalf("rewrite changed %d rows, %v", changed, err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		sealed, err := tx.sealedPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID())
		if err == nil && sealed.FirstPublication {
			t.Error("rewritten record still claims the first publication")
		}
		return err
	}); err != nil {
		t.Fatalf("sealed read of the rewritten record = %v, want it consistent with its key", err)
	}
	if err := read(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("read of an update over an unpublished run = %v, want ErrParentKeyMismatch", err)
	}
}
