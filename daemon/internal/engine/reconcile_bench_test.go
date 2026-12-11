package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	reconcileBenchProjectID domain.ProjectID = "project-bench"
	reconcileBenchDeviceA   domain.DeviceID  = "device-a"
	reconcileBenchDeviceB   domain.DeviceID  = "device-b"
)

var (
	reconcileBenchSpecDigest   = domain.Digest("sha256:" + strings.Repeat("1", 64))
	reconcileBenchPolicyDigest = domain.Digest("sha256:" + strings.Repeat("2", 64))
	reconcileBenchPairedAt     = time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
)

type reconcileBenchFixture struct {
	store  *store.Store
	signet *signet.Service
	driver *fake.StageDriver
	engine *engine.Engine
}

func openReconcileBenchFixture(b *testing.B, root string) *reconcileBenchFixture {
	b.Helper()
	st := storetest.Open(b, filepath.Join(root, "freeside.db"), store.Options{})
	blobs, err := signet.NewBlobStore(filepath.Join(root, "blobs"))
	if err != nil {
		b.Fatalf("signet.NewBlobStore: %v", err)
	}
	attention := signet.NewService(st, signet.WithBlobStore(blobs))
	driver, err := fake.NewStageDriverAt(filepath.Join(root, "driver"))
	if err != nil {
		b.Fatalf("fake.NewStageDriverAt: %v", err)
	}
	wf, err := engine.New(st, attention, driver)
	if err != nil {
		b.Fatalf("engine.New: %v", err)
	}
	return &reconcileBenchFixture{
		store:  st,
		signet: attention,
		driver: driver,
		engine: wf,
	}
}

func seedReconcileBenchRuns(b *testing.B, f *reconcileBenchFixture, count int) []domain.RunID {
	b.Helper()
	ctx := b.Context()
	runIDs := make([]domain.RunID, count)
	for i := range count {
		runID := domain.RunID(fmt.Sprintf("run-%04d", i+1))
		if _, err := f.engine.StartFakeRun(ctx, engine.FakeRunSpec{
			RunID:        runID,
			ProjectID:    reconcileBenchProjectID,
			SpecDigest:   reconcileBenchSpecDigest,
			PolicyDigest: reconcileBenchPolicyDigest,
		}); err != nil {
			b.Fatalf("StartFakeRun(%s): %v", runID, err)
		}
		runIDs[i] = runID
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, id := range []domain.DeviceID{reconcileBenchDeviceA, reconcileBenchDeviceB} {
			if err := tx.PutDevice(ctx, domain.Device{
				ID:          id,
				DisplayName: string(id),
				Status:      domain.DeviceActive,
				PairedAt:    reconcileBenchPairedAt,
				Scope:       domain.DeviceScopeOperator,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed devices: %v", err)
	}
	snap, err := f.signet.Bootstrap(ctx)
	if err != nil {
		b.Fatalf("Bootstrap after seed: %v", err)
	}
	if len(snap.Runs) != count || len(snap.AttentionItems) != count {
		b.Fatalf("seeded runs/items = %d/%d, want %d/%d", len(snap.Runs), len(snap.AttentionItems), count, count)
	}
	return runIDs
}

func approveReconcileBenchRuns(b *testing.B, f *reconcileBenchFixture, runIDs []domain.RunID) {
	b.Helper()
	ctx := b.Context()
	for _, runID := range runIDs {
		item, err := f.signet.GetAttentionItem(ctx, domain.ItemID("approval-"+string(runID)))
		if err != nil {
			b.Fatalf("get approval for %s: %v", runID, err)
		}
		res, err := f.signet.Submit(ctx, signet.ClientCommand{
			CommandID:             fmt.Sprintf("approve-%s", runID),
			DeviceID:              reconcileBenchDeviceA,
			ExpectedEntityVersion: item.EntityVersion,
			Payload: signet.DecisionPayload{
				ItemID:          item.Item.ID,
				Action:          domain.ActionApprove,
				ItemVersion:     item.Item.ItemVersion,
				PRHeadSHA:       item.Item.PRHeadSHA,
				ArtifactDigests: item.Item.ArtifactDigests,
			},
		})
		if err != nil {
			b.Fatalf("approve %s: %v", runID, err)
		}
		if res.Revision <= 0 {
			b.Fatalf("approve %s revision = %d, want > 0", runID, res.Revision)
		}
	}
}

func BenchmarkReconcileSteadyState(b *testing.B) {
	for _, count := range []int{50, 200} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			ctx := b.Context()
			f := openReconcileBenchFixture(b, b.TempDir())
			seedReconcileBenchRuns(b, f, count)
			settled := false
			for range 20 {
				res, err := f.engine.Reconcile(ctx)
				if err != nil {
					b.Fatalf("settle Reconcile: %v", err)
				}
				if res == (engine.ReconcileResult{}) {
					settled = true
					break
				}
			}
			if !settled {
				b.Fatal("Reconcile did not settle within 20 passes")
			}
			b.ReportAllocs()
			for b.Loop() {
				res, err := f.engine.Reconcile(ctx)
				if err != nil {
					b.Fatal(err)
				}
				if res != (engine.ReconcileResult{}) {
					b.Fatalf("steady-state Reconcile = %+v, want zero", res)
				}
			}
			b.ReportMetric(float64(count), "runs/op")
		})
	}
}

func BenchmarkReconcileActiveWork(b *testing.B) {
	for _, count := range []int{50, 200} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			ctx := b.Context()
			root := b.TempDir()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				iterDir, err := os.MkdirTemp(root, "iter-")
				if err != nil {
					b.Fatal(err)
				}
				f := openReconcileBenchFixture(b, iterDir)
				runIDs := seedReconcileBenchRuns(b, f, count)
				approveReconcileBenchRuns(b, f, runIDs)
				b.StartTimer()
				res, err := f.engine.Reconcile(ctx)
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
				if res.RunTransitions != 2*count {
					b.Fatalf("Reconcile transitions = %d, want %d", res.RunTransitions, 2*count)
				}
				for _, runID := range runIDs {
					item, err := f.signet.GetAttentionItem(ctx, domain.ItemID("feedback-"+string(runID)))
					if err != nil {
						b.Fatalf("get feedback for %s: %v", runID, err)
					}
					if item.Item.Status != domain.StatusOpen {
						b.Fatalf("feedback %s status = %q, want open", runID, item.Item.Status)
					}
				}
				if err := f.store.Close(); err != nil {
					b.Fatal(err)
				}
				if err := os.RemoveAll(iterDir); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(count), "runs/op")
		})
	}
}
