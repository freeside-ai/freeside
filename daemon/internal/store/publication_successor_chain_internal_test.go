package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestPublicationSuccessorChainRegatesEachDecodedRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReentry(t, domain.ReadinessInvalidationBaseAdvanced, reentryOptions{})
	if err := f.record(t, f.authority); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err := f.st.db.QueryRowContext(ctx, `SELECT payload FROM outbox WHERE idempotency_key = ?`,
		f.authority.Key()).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	rewritten := []byte(strings.ReplaceAll(string(payload), reentryBase2, reentryBase3))
	if _, err := f.st.db.ExecContext(ctx, `UPDATE outbox SET payload = ?, payload_digest = ? WHERE idempotency_key = ?`,
		rewritten, contentaddr.Sum(rewritten), f.authority.Key()); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		decoded, err := tx.dispatchedPublicationSuccessors(ctx, f.run.ID)
		if err != nil || len(decoded) != 1 || decoded[0].Reentry.BaseSHA != reentryBase3 {
			t.Fatalf("history scan = %#v, %v; want the rewritten row decoded", decoded, err)
		}
		chain, err := tx.PublicationSuccessorChain(ctx, f.run.ID)
		if !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("chain over a rewritten row = %#v, %v; want ErrParentKeyMismatch", chain, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
