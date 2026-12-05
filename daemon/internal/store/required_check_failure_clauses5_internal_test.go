package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRequiredCheckFailureStoreRefusesAJobNamingACredential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	binding := domain.ReadyItemPRBinding{Repo: "owner/repo", RepositoryID: 123, PRNumber: 7}
	failure := checkFailureRecord("run-check", binding, strings.Repeat("a", 40), 900)
	leaking := failure
	leaking.Jobs = append([]domain.CheckFailureJob(nil), failure.Jobs...)
	leaking.Jobs[0].Name = "ghp_" + strings.Repeat("a", 36)
	if err := st.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.RecordRequiredCheckFailure(ctx, leaking)
		return err
	}); err == nil {
		t.Fatal("the store recorded a job naming a credential")
	}
	recordCheckFailure(t, st, failure)
	body, err := json.Marshal(leaking)
	if err != nil {
		t.Fatal(err)
	}
	digest := domain.Digest(contentaddr.Sum(body))
	if _, err := st.db.ExecContext(ctx, `UPDATE outbox SET payload = ?, payload_digest = ? WHERE idempotency_key = ?`,
		body, string(digest), failure.Key()); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetRequiredCheckFailure(ctx, "run-check", digest)
		return err
	}); err == nil {
		t.Fatal("the store read back a job naming a credential")
	}
}
