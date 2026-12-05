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

func TestDuplicateSearchReadRefusesARowFiledUnderAnotherFinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.db")
	st := storetest.Open(t, path, store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")
	search := duplicateRecord(t, fx, fx.findings[3].ID, domain.FollowUpSourceDeferredDisposition)
	if err := putDuplicateSearch(ctx, st, search); err != nil {
		t.Fatal(err)
	}
	moved := fx.findings[2].ID
	st = tamperStore(t, path, st, `UPDATE duplicate_searches SET finding_id = ?
		WHERE adjudication_digest = ? AND finding_id = ?`,
		string(moved), string(search.AdjudicationDigest), string(search.FindingID))
	if _, err := getDuplicateSearch(ctx, st, search.AdjudicationDigest, moved); !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("read under another finding's key = %v, want ErrRowInconsistent", err)
	}
}
