package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRequiredCheckFailureRecordsOnceUnderItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	binding := domain.ReadyItemPRBinding{Repo: "owner/repo", RepositoryID: 123, PRNumber: 7}
	failure := checkFailureRecord("run-check", binding, strings.Repeat("a", 40), 900)
	digest := recordCheckFailure(t, st, failure)
	if replayed := recordCheckFailure(t, st, failure); replayed != digest {
		t.Fatalf("replay digest = %s, want %s", replayed, digest)
	}
	other := failure
	other.Jobs = []domain.CheckFailureJob{failure.Jobs[0]}
	other.Jobs[0].ExcerptDigest = domain.Digest("sha256:" + strings.Repeat("2", 64))
	err := st.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.RecordRequiredCheckFailure(ctx, other)
		return err
	})
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("another record under the same key = %v, want ErrImmutableTransition", err)
	}
}

func TestRequiredCheckFailureReadRefusesARecordUnderAnotherKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	binding := domain.ReadyItemPRBinding{Repo: "owner/repo", RepositoryID: 123, PRNumber: 7}
	failure := checkFailureRecord("run-check", binding, strings.Repeat("a", 40), 900)
	digest := recordCheckFailure(t, st, failure)
	moved := failure
	moved.HeadSHA = strings.Repeat("b", 40)
	if _, err := st.db.ExecContext(ctx, `UPDATE outbox SET idempotency_key = ? WHERE idempotency_key = ?`,
		moved.Key(), failure.Key()); err != nil {
		t.Fatal(err)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetRequiredCheckFailure(ctx, "run-check", digest)
		return err
	})
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("record stored under another head's key = %v, want ErrParentKeyMismatch", err)
	}
}
