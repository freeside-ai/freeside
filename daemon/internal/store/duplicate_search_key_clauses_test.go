package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestDuplicateSearchUnderARevisedAdjudicationIsNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	fx := seedFiling(t, ctx, st, "project-1")
	finding := fx.findings[3].ID
	if err := putDuplicateSearch(ctx, st, duplicateRecord(t, fx, finding, domain.FollowUpSourceDeferredDisposition)); err != nil {
		t.Fatal(err)
	}
	revised := domain.Digest(contentaddr.Sum([]byte("revised adjudication")))
	if _, err := getDuplicateSearch(ctx, st, revised, finding); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("search under a revised adjudication = %v, want ErrNotFound", err)
	}
}
