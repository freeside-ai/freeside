package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestDuplicateSearchWriteRefusesARecordOverTheReadBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")
	pending := fx.findings[3].ID
	oversized := fx
	oversized.target.Repo = "owner/" + strings.Repeat("r", domain.MaxDuplicateSearchBytes)
	search := duplicateRecord(t, oversized, pending, domain.FollowUpSourceDeferredDisposition)
	if err := putDuplicateSearch(ctx, st, search); err == nil {
		t.Fatal("put of a record over the read bound succeeded")
	}
	if _, err := getDuplicateSearch(ctx, st, fx.adjudication.Digest, pending); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("read after the refused put = %v, want ErrNotFound", err)
	}
}
