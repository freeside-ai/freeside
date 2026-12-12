package store_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func benchStoreRun(runID domain.RunID, stageID domain.StageID) domain.Run {
	return domain.Run{
		ID:           runID,
		ProjectID:    "proj-1",
		SpecDigest:   "sha256:spec",
		PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID:    stageID,
			RunID: runID,
			Name:  "implementation",
		}},
	}
}

func seedStoreBenchFixture(b *testing.B, count int) (*store.Store, domain.RunID) {
	b.Helper()
	ctx := b.Context()
	dbPath := filepath.Join(b.TempDir(), "store.db")
	s := storetest.Open(b, dbPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		for i := range count {
			runID := domain.RunID(fmt.Sprintf("run-%04d", i))
			stageID := domain.StageID(fmt.Sprintf("stage-%04d", i))
			if err := tx.PutRun(ctx, benchStoreRun(runID, stageID)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed %d runs: %v", count, err)
	}
	var seeded int
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		runs, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		seeded = len(runs)
		return nil
	}); err != nil {
		b.Fatalf("verify seeded runs: %v", err)
	}
	if seeded != count {
		b.Fatalf("seeded runs = %d, want %d", seeded, count)
	}
	return s, domain.RunID(fmt.Sprintf("run-%04d", count/2))
}

func BenchmarkStoreRead(b *testing.B) {
	for _, count := range []int{200, 800} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			ctx := b.Context()
			s, target := seedStoreBenchFixture(b, count)
			readAndCheck := func() {
				b.Helper()
				if err := s.Read(ctx, func(tx *store.ReadTx) error {
					got, err := tx.GetRun(ctx, target)
					if err != nil {
						return err
					}
					if got.ID != target {
						return fmt.Errorf("run ID = %q, want %q", got.ID, target)
					}
					runs, err := tx.ListRuns(ctx)
					if err != nil {
						return err
					}
					if len(runs) != count {
						return fmt.Errorf("run count = %d, want %d", len(runs), count)
					}
					return nil
				}); err != nil {
					b.Fatal(err)
				}
			}
			readAndCheck()
			b.ReportAllocs()
			for b.Loop() {
				readAndCheck()
			}
			b.ReportMetric(float64(count), "runs/op")
		})
	}
}

func BenchmarkStoreWrite(b *testing.B) {
	for _, count := range []int{200, 800} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			ctx := b.Context()
			s, _ := seedStoreBenchFixture(b, count)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				runID := domain.RunID(fmt.Sprintf("run-write-%06d", i))
				stageID := domain.StageID(fmt.Sprintf("stage-write-%06d", i))
				run := benchStoreRun(runID, stageID)
				if err := s.Write(ctx, func(tx *store.WriteTx) error {
					return tx.PutRun(ctx, run)
				}); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			var total int
			if err := s.Read(ctx, func(tx *store.ReadTx) error {
				runs, err := tx.ListRuns(ctx)
				if err != nil {
					return err
				}
				total = len(runs)
				return nil
			}); err != nil {
				b.Fatal(err)
			}
			want := count + b.N
			if total != want {
				b.Fatalf("run count after writes = %d, want %d", total, want)
			}
			b.ReportMetric(1, "tx/op")
		})
	}
}

func BenchmarkStoreContention(b *testing.B) {
	for _, count := range []int{200, 800} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			ctx := b.Context()
			s, target := seedStoreBenchFixture(b, count)
			var (
				writeSeq atomic.Int64
				mu       sync.Mutex
				samples  []int64
				firstErr error
			)
			recordErr := func(err error) {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				var local []int64
				for pb.Next() {
					readStart := time.Now()
					if err := s.Read(ctx, func(tx *store.ReadTx) error {
						got, err := tx.GetRun(ctx, target)
						if err != nil {
							return err
						}
						if got.ID != target {
							return fmt.Errorf("run ID = %q, want %q", got.ID, target)
						}
						return nil
					}); err != nil {
						recordErr(err)
						return
					}
					local = append(local, time.Since(readStart).Nanoseconds())

					seq := writeSeq.Add(1)
					runID := domain.RunID(fmt.Sprintf("run-contend-%06d", seq))
					stageID := domain.StageID(fmt.Sprintf("stage-contend-%06d", seq))
					run := benchStoreRun(runID, stageID)
					writeStart := time.Now()
					if err := s.Write(ctx, func(tx *store.WriteTx) error {
						return tx.PutRun(ctx, run)
					}); err != nil {
						recordErr(err)
						return
					}
					local = append(local, time.Since(writeStart).Nanoseconds())
				}
				mu.Lock()
				samples = append(samples, local...)
				mu.Unlock()
			})
			b.StopTimer()
			if firstErr != nil {
				b.Fatal(firstErr)
			}
			if writes := writeSeq.Load(); writes != int64(b.N) {
				b.Fatalf("write count = %d, want %d", writes, b.N)
			}
			wantSamples := 2 * b.N
			if len(samples) != wantSamples {
				b.Fatalf("sample count = %d, want %d", len(samples), wantSamples)
			}
			var total int
			if err := s.Read(ctx, func(tx *store.ReadTx) error {
				runs, err := tx.ListRuns(ctx)
				if err != nil {
					return err
				}
				total = len(runs)
				return nil
			}); err != nil {
				b.Fatal(err)
			}
			want := count + b.N
			if total != want {
				b.Fatalf("run count after contention = %d, want %d", total, want)
			}
			slices.Sort(samples)
			var sum int64
			for _, ns := range samples {
				sum += ns
			}
			mean := float64(sum) / float64(len(samples))
			p99Index := (len(samples)*99+99)/100 - 1
			b.ReportMetric(mean, "wait-ns/op")
			b.ReportMetric(float64(samples[p99Index]), "p99-ns")
		})
	}
}
