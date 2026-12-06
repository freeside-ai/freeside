package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type racingAttention struct {
	attentionService
	race func(context.Context) error
}

func (a racingAttention) PutItem(ctx context.Context, item domain.AttentionItem) error {
	if err := a.race(ctx); err != nil {
		return err
	}
	return a.attentionService.PutItem(ctx, item)
}

func TestProductionQuarantineCreateRaceRefusesADivergentWinner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, st := newQuarantineEngine(t, ctx)
	runID := domain.RunID("run-create-race")
	seedProductionOwnershipRun(t, ctx, st, productionOwnershipRun(runID))
	attention := racingAttention{attentionService: e.signet, race: func(ctx context.Context) error {
		foreign, err := productionQuarantineItem(
			productionQuarantineItemID(runID), "run-other", "project-other", "Some other notice.")
		if err != nil {
			return err
		}
		return st.Write(ctx, func(tx *store.WriteTx) error {
			if err := storetest.BindSubject(ctx, tx, &foreign); err != nil {
				return err
			}
			return tx.PutAttentionItem(ctx, foreign)
		})
	}}
	err := recordProductionQuarantine(
		ctx, st, attention, productionMarkerQuarantinePrefix, runID, "project-1", productionQuarantineUnreadable)
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("quarantine after a divergent concurrent create = %v, want ErrParentKeyMismatch", err)
	}
}

func TestProductionQuarantineReleaseRaceConvergesOnlyOnAConcludedNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		decide  bool
		wantErr bool
	}{
		"operator decision won":           {decide: true},
		"write failed, notice still open": {wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, st := newQuarantineEngine(t, ctx)
			runID := domain.RunID("run-release-race")
			seedProductionOwnershipRun(t, ctx, st, productionOwnershipRun(runID))
			if err := recordProductionQuarantine(
				ctx, st, e.signet, productionMarkerQuarantinePrefix, runID, "project-1",
				productionQuarantineUnreadable,
			); err != nil {
				t.Fatal(err)
			}
			attention := racingAttention{attentionService: e.signet, race: func(ctx context.Context) error {
				if !tc.decide {
					return store.ErrStaleWrite
				}
				decided := requireQuarantineItem(t, ctx, st, runID)
				decided.Status = domain.StatusResolved
				decided.ItemVersion++
				return st.Write(ctx, func(tx *store.WriteTx) error {
					return tx.PutAttentionItem(ctx, domaintest.MustConclude(decided))
				})
			}}
			err := releaseProductionQuarantine(ctx, st, attention, productionMarkerQuarantinePrefix, runID)
			if (err != nil) != tc.wantErr {
				t.Fatalf("release under a lost race = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}
