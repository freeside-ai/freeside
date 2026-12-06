package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestRecordingANewShadowApprovalLeavesTheActiveOneSelected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	profile := trustProfileForRepo(t, "example/repo", 44, shadowConfigurationDigest("1"))
	active := shadowConfigurationApproval(t, profile.Repo, profile.RepositoryID, shadowConfigurationDigest("a"))
	recorded := shadowConfigurationApproval(t, profile.Repo, profile.RepositoryID, shadowConfigurationDigest("b"))
	t0 := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, active, t0); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(ctx, profile.Repo, active.Source, active.ApprovalDigest, t0)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordInactiveShadowReviewConfigurationApproval(ctx, recorded, t0.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	assertCurrentShadowConfiguration(t, st, active)
}
