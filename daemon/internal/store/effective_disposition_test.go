package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func effectiveDispositions(
	t *testing.T, st *store.Store, runID domain.RunID, throughRound int,
) []store.EffectiveFindingDisposition {
	t.Helper()
	ctx := context.Background()
	var out []store.EffectiveFindingDisposition
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		out, err = tx.EffectiveFindingDispositions(ctx, runID, throughRound)
		return err
	}); err != nil {
		t.Fatalf("effective dispositions through round %d: %v", throughRound, err)
	}
	return out
}

func TestEffectiveDispositionReadsDeclinedFromTheReversingRound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runID := domain.RunID("run-effective-reversed")
	fx := seedSupersession(t, filepath.Join(t.TempDir(), "store.db"), runID, domain.ActionContinueUnderPolicy)
	defer func() { _ = fx.st.Close() }()
	if err := putSupersession(fx.st, fx.record); err != nil {
		t.Fatalf("put: %v", err)
	}

	before := effectiveDispositions(t, fx.st, runID, 1)
	if len(before) != 1 || before[0].Stored.FindingID != "finding-a" ||
		before[0].Effective != domain.ReviewDispositionFixed || before[0].Supersession != nil {
		t.Fatalf("before the reversing round = %#v, want the stored fixed disposition", before)
	}
	for _, throughRound := range []int{2, 3, 9} {
		got := effectiveDispositions(t, fx.st, runID, throughRound)
		if len(got) != 1 || !reflect.DeepEqual(got[0].Stored, before[0].Stored) ||
			got[0].Stored.Disposition != domain.ReviewDispositionFixed ||
			got[0].Effective != domain.ReviewDispositionDeclined ||
			got[0].Supersession == nil || !reflect.DeepEqual(*got[0].Supersession, fx.record) {
			t.Fatalf("through round %d = %#v, want declined through the record over the stored fixed row",
				throughRound, got)
		}
	}
	for _, effective := range effectiveDispositions(t, fx.st, supersessionOtherRun, 9) {
		if effective.Effective != effective.Stored.Disposition || effective.Supersession != nil {
			t.Fatalf("unreversed finding changed: %#v", effective)
		}
	}

	if err := fx.st.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.EffectiveFindingDispositions(ctx, runID, 0)
		return err
	}); !errors.Is(err, domain.ErrNonPositive) {
		t.Fatalf("through round 0 = %v, want ErrNonPositive", err)
	}
}

func TestEffectiveDispositionFollowsALaterStoredRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runID := domain.RunID("run-effective-relisted")
	fx := seedSupersession(t, filepath.Join(t.TempDir(), "store.db"), runID, domain.ActionContinueUnderPolicy)
	defer func() { _ = fx.st.Close() }()
	if err := putSupersession(fx.st, fx.record); err != nil {
		t.Fatalf("put: %v", err)
	}
	relisted := adjudicationReviewRecord(
		t, runID, 3, []domain.FindingID{"finding-a"}, supersessionAt.Add(3*time.Hour))
	if err := fx.st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutReviewRecord(ctx, relisted, []domain.Finding{
			adjudicationFinding("finding-a", runID, "daemon/a.go", supersessionAt),
		}); err != nil {
			return err
		}
		if err := putDriftRound(ctx, t, tx, runID, 4); err != nil {
			return err
		}
		return tx.PutFindingDisposition(ctx, domain.ReviewDispositionRecord{
			FindingID: "finding-a", RunID: runID, Round: 3,
			Disposition: domain.ReviewDispositionFixed, Reason: "fixed again",
			RemediationInvocationID: domain.InvocationID("review-" + string(runID) + "-4"),
			CreatedAt:               supersessionAt.Add(4 * time.Hour),
		})
	}); err != nil {
		t.Fatalf("relist and fix again: %v", err)
	}

	if got := effectiveDispositions(t, fx.st, runID, 2); len(got) != 1 || got[0].Stored.Round != 1 ||
		got[0].Effective != domain.ReviewDispositionDeclined {
		t.Fatalf("through round 2 = %#v, want the reversed round-1 row", got)
	}
	for _, throughRound := range []int{3, 4} {
		got := effectiveDispositions(t, fx.st, runID, throughRound)
		if len(got) != 1 || got[0].Stored.Round != 3 ||
			got[0].Effective != domain.ReviewDispositionFixed || got[0].Supersession != nil {
			t.Fatalf("through round %d = %#v, want the later fixed row", throughRound, got)
		}
	}
}
