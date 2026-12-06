package store_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func shadowConfigurationDigest(char string) domain.Digest {
	return domain.Digest("sha256:" + strings.Repeat(char, 64))
}

func shadowConfigurationApproval(
	t *testing.T, repo string, repositoryID int64, configuration domain.Digest,
) domain.ShadowReviewConfigurationApproval {
	t.Helper()
	approval, err := domain.NewShadowReviewConfigurationApproval(
		domain.ShadowReviewConfigurationApprovalInput{
			Repo: repo, RepositoryID: repositoryID,
			Source:              domain.ShadowReviewClaudeLocal,
			ConfigurationDigest: configuration,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return approval
}

func TestShadowReviewConfigurationApprovalRotationReplayAndRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, path, store.Options{})
	profile := trustProfileForRepo(
		t, "example/repo", 44, shadowConfigurationDigest("1"),
	)
	approvalA := shadowConfigurationApproval(
		t, profile.Repo, profile.RepositoryID, shadowConfigurationDigest("a"),
	)
	approvalB := shadowConfigurationApproval(
		t, profile.Repo, profile.RepositoryID, shadowConfigurationDigest("b"),
	)
	t0 := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, approvalA, t0); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(
			ctx, profile.Repo, approvalA.Source, approvalA.ApprovalDigest, t0,
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(
			ctx, approvalB, t0.Add(time.Minute),
		); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(
			ctx, profile.Repo, approvalB.Source, approvalB.ApprovalDigest, t0.Add(time.Minute),
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordInactiveShadowReviewConfigurationApproval(ctx, approvalA, t0)
	}); err != nil {
		t.Fatal(err)
	}
	assertCurrentShadowConfiguration(t, st, approvalB)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ActivateShadowReviewConfigurationApproval(
			ctx, profile.Repo, approvalA.Source, approvalA.ApprovalDigest, t0.Add(2*time.Minute),
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = storetest.Open(t, path, store.Options{})
	assertCurrentShadowConfiguration(t, st, approvalA)
}

func assertCurrentShadowConfiguration(
	t *testing.T, st *store.Store, want domain.ShadowReviewConfigurationApproval,
) {
	t.Helper()
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		inspection, err := tx.InspectCurrentShadowReviewConfigurationApproval(
			context.Background(), want.Repo, want.Source,
		)
		if err == nil && (inspection.ReconstructionError != nil ||
			inspection.Approval != want) {
			t.Fatalf("current shadow approval = %#v, want %#v", inspection, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireShadowReviewConfigurationApprovedIsIndependentAndExact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	routed := shadowConfigurationDigest("1")
	effective := shadowConfigurationDigest("a")
	profileA := trustProfileForRepo(t, "example/alpha", 1, routed)
	profileB := trustProfileForRepo(t, "example/beta", 2, routed)
	approvalA := shadowConfigurationApproval(t, profileA.Repo, profileA.RepositoryID, effective)
	approvalB := shadowConfigurationApproval(t, profileB.Repo, profileB.RepositoryID, effective)
	t0 := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, profile := range []domain.AutomationTrustProfile{profileA, profileB} {
			if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
				return err
			}
		}
		for _, approval := range []domain.ShadowReviewConfigurationApproval{approvalA, approvalB} {
			if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, approval, t0); err != nil {
				return err
			}
			if err := tx.ActivateShadowReviewConfigurationApproval(
				ctx, approval.Repo, approval.Source, approval.ApprovalDigest, t0,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireShadowReviewConfigurationApproved(
			ctx, domain.ShadowReviewClaudeLocal, effective,
		); err != nil {
			return err
		}
		if err := tx.RequireReviewConfigurationApproved(ctx, effective); !errors.Is(
			err, domain.ErrReviewConfigurationUnapproved,
		) {
			t.Fatalf("shadow digest passed routed gate: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("matching shadow approvals: %v", err)
	}
	for _, tc := range []struct {
		name      string
		source    domain.ShadowReviewSource
		effective domain.Digest
	}{
		{"configuration drift", domain.ShadowReviewClaudeLocal, shadowConfigurationDigest("b")},
		{"source mismatch", "unregistered", effective},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := st.Read(ctx, func(tx *store.ReadTx) error {
				return tx.RequireShadowReviewConfigurationApproved(ctx, tc.source, tc.effective)
			})
			if !errors.Is(err, domain.ErrShadowReviewConfigUnapproved) {
				t.Fatalf("gate error = %v, want unapproved", err)
			}
		})
	}
	rotatedProfile := trustProfileForRepo(t, profileA.Repo, 3, routed)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, rotatedProfile, t0.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireShadowReviewConfigurationApproved(
			ctx, domain.ShadowReviewClaudeLocal, effective,
		)
	})
	if !errors.Is(err, domain.ErrShadowReviewConfigUnapproved) {
		t.Fatalf("repository identity drift error = %v, want unapproved", err)
	}
	if got, err := readTrustProfile(st, profileB.Repo); err != nil || !reflect.DeepEqual(got, profileB) {
		t.Fatalf("valid v6 profile changed by shadow approval: got=%#v err=%v", got, err)
	}
}

func TestRequireShadowReviewConfigurationApprovedFailsClosedOnAbsenceButPropagatesSourceError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	profile := trustProfileForRepo(t, "example/repo", 1, shadowConfigurationDigest("1"))
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, profile, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireShadowReviewConfigurationApproved(
			ctx, domain.ShadowReviewClaudeLocal, shadowConfigurationDigest("a"),
		)
	})
	if !errors.Is(err, domain.ErrShadowReviewConfigUnapproved) ||
		!errors.Is(err, store.ErrNotFound) {
		t.Fatalf("absent approval error = %v, want unapproved + not found", err)
	}
	err = st.Read(ctx, func(tx *store.ReadTx) error {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return tx.RequireShadowReviewConfigurationApproved(
			canceled, domain.ShadowReviewClaudeLocal, shadowConfigurationDigest("a"),
		)
	})
	if !errors.Is(err, context.Canceled) ||
		errors.Is(err, domain.ErrShadowReviewConfigUnapproved) {
		t.Fatalf("canceled gate error = %v, want operational context cancellation", err)
	}
}

func readTrustProfile(
	st *store.Store, repo string,
) (domain.AutomationTrustProfile, error) {
	var profile domain.AutomationTrustProfile
	err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.LatestTrustProfile(context.Background(), repo)
		return err
	})
	return profile, err
}

func TestActivateShadowReviewConfigurationApprovalRefusesAStaleRepositoryID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	profile := trustProfileForRepo(t, "example/repo", 44, shadowConfigurationDigest("1"))
	stale := shadowConfigurationApproval(t, profile.Repo, 43, shadowConfigurationDigest("a"))
	t0 := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, stale, t0); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(ctx, profile.Repo, stale.Source, stale.ApprovalDigest, t0)
	})
	if !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("stale repository id activation = %v, want %v", err, domain.ErrRepositoryIdentityMismatch)
	}
}

func TestRotatingShadowApprovalLeavesTheSameRepositorysProfileAndRoutedGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	routed := shadowConfigurationDigest("1")
	profile := trustProfileForRepo(t, "example/alpha", 1, routed)
	first := shadowConfigurationApproval(t, profile.Repo, profile.RepositoryID, shadowConfigurationDigest("a"))
	second := shadowConfigurationApproval(t, profile.Repo, profile.RepositoryID, shadowConfigurationDigest("b"))
	t0 := time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(ctx, profile, t0); err != nil {
			return err
		}
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, first, t0); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(
			ctx, first.Repo, first.Source, first.ApprovalDigest, t0,
		)
	}); err != nil {
		t.Fatal(err)
	}
	before, err := readTrustProfile(st, profile.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, second, t0.Add(time.Minute)); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(
			ctx, second.Repo, second.Source, second.ApprovalDigest, t0.Add(time.Minute),
		)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := readTrustProfile(st, profile.Repo); err != nil || !reflect.DeepEqual(got, before) || !reflect.DeepEqual(got, profile) {
		t.Fatalf("profile after shadow rotation = %#v, %v; want %#v", got, err, profile)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.RequireReviewConfigurationApproved(ctx, routed); err != nil {
			return fmt.Errorf("routed gate: %w", err)
		}
		if err := tx.RequireShadowReviewConfigurationApproved(
			ctx, domain.ShadowReviewClaudeLocal, second.ConfigurationDigest,
		); err != nil {
			return fmt.Errorf("rotated shadow gate: %w", err)
		}
		if err := tx.RequireShadowReviewConfigurationApproved(
			ctx, domain.ShadowReviewClaudeLocal, first.ConfigurationDigest,
		); !errors.Is(err, domain.ErrShadowReviewConfigUnapproved) {
			t.Errorf("retired shadow gate = %v, want unapproved", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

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
