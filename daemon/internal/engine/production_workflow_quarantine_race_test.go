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

func TestProductionQuarantineWriteLosingToClosureRecordsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		seed  bool
		write func(context.Context, *store.Store, attentionService, domain.RunID) error
		check func(*testing.T, context.Context, *store.Store, domain.RunID, *domain.AttentionItem)
	}{
		"create": {
			write: func(ctx context.Context, st *store.Store, attention attentionService, runID domain.RunID) error {
				return recordProductionQuarantine(ctx, st, attention, productionMarkerQuarantinePrefix,
					runID, "project-1", productionQuarantineUnreadable)
			},
			check: func(t *testing.T, ctx context.Context, st *store.Store, runID domain.RunID, _ *domain.AttentionItem) {
				requireNoQuarantineItem(t, ctx, st, runID)
			},
		},
		"refresh": {
			seed: true,
			write: func(ctx context.Context, st *store.Store, attention attentionService, runID domain.RunID) error {
				return recordProductionQuarantine(ctx, st, attention, productionMarkerQuarantinePrefix,
					runID, "project-1", productionQuarantineUnsupportedVersion)
			},
			check: func(t *testing.T, ctx context.Context, st *store.Store, runID domain.RunID, seeded *domain.AttentionItem) {
				got := requireQuarantineItem(t, ctx, st, runID)
				if got.ItemVersion != seeded.ItemVersion || got.Reason != seeded.Reason {
					t.Fatalf("quarantine item after a lost refresh = version %d reason %q, want version %d reason %q",
						got.ItemVersion, got.Reason, seeded.ItemVersion, seeded.Reason)
				}
			},
		},
		"release": {
			seed: true,
			write: func(ctx context.Context, st *store.Store, attention attentionService, runID domain.RunID) error {
				return releaseProductionQuarantine(ctx, st, attention, productionMarkerQuarantinePrefix, runID)
			},
			check: func(t *testing.T, ctx context.Context, st *store.Store, runID domain.RunID, _ *domain.AttentionItem) {
				if got := requireQuarantineItem(t, ctx, st, runID); got.Status != domain.StatusOpen {
					t.Fatalf("quarantine item after a lost release = %q, want open", got.Status)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, st := newQuarantineEngine(t, ctx)
			runID := domain.RunID("run-closure-race")
			seedProductionOwnershipRun(t, ctx, st, productionOwnershipRun(runID))
			var seeded *domain.AttentionItem
			if tc.seed {
				if err := recordProductionQuarantine(
					ctx, st, e.signet, productionMarkerQuarantinePrefix, runID, "project-1",
					productionQuarantineUnreadable,
				); err != nil {
					t.Fatal(err)
				}
				item := requireQuarantineItem(t, ctx, st, runID)
				seeded = &item
			}
			attention := racingAttention{attentionService: e.signet, race: func(context.Context) error {
				closeWorkflowForTest(t, st, runID, false)
				return nil
			}}
			if err := tc.write(ctx, st, attention, runID); err != nil {
				t.Fatalf("%s write that lost to a closure = %v, want nil", name, err)
			}
			tc.check(t, ctx, st, runID, seeded)
		})
	}
}

func TestProductionQuarantineCreateSurfacesOtherWriteErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, st := newQuarantineEngine(t, ctx)
	runID := domain.RunID("run-create-write-error")
	seedProductionOwnershipRun(t, ctx, st, productionOwnershipRun(runID))
	writeFailed := errors.New("attention write failed")
	attention := racingAttention{attentionService: e.signet, race: func(context.Context) error {
		return writeFailed
	}}
	err := recordProductionQuarantine(
		ctx, st, attention, productionMarkerQuarantinePrefix, runID, "project-1", productionQuarantineUnreadable)
	if !errors.Is(err, writeFailed) {
		t.Fatalf("quarantine create after a failed write = %v, want %v", err, writeFailed)
	}
}
