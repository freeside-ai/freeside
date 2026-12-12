package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	checkpointBenchRunCount = 50
	checkpointFilename      = "latest.backup"
)

var (
	checkpointBenchSpecDigest   = domain.Digest("sha256:" + strings.Repeat("3", 64))
	checkpointBenchPolicyDigest = domain.Digest("sha256:" + strings.Repeat("4", 64))
)

type checkpointBenchFixture struct {
	dir           string
	checkpointDir string
	store         *store.Store
	files         *store.LocalBackupFiles
}

func openCheckpointBenchFixture(b *testing.B, root string) *checkpointBenchFixture {
	b.Helper()
	ctx := b.Context()
	iterDir, err := os.MkdirTemp(root, "iter-")
	if err != nil {
		b.Fatal(err)
	}
	dbPath := filepath.Join(iterDir, "freeside.db")
	blobs, err := signet.NewBlobStore(dbPath + ".blobs")
	if err != nil {
		b.Fatalf("signet.NewBlobStore: %v", err)
	}
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		b.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(blobs, nil, engine.BackupPayloadExtractors())
	if err != nil {
		b.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	st := storetest.Open(b, dbPath, store.Options{BackupHealthSource: source})
	attention := signet.NewService(st, signet.WithBlobStore(blobs))
	driver, err := fake.NewStageDriverAt(filepath.Join(iterDir, "driver"))
	if err != nil {
		b.Fatalf("fake.NewStageDriverAt: %v", err)
	}
	wf, err := engine.New(st, attention, driver)
	if err != nil {
		b.Fatalf("engine.New: %v", err)
	}
	for i := range checkpointBenchRunCount {
		runID := domain.RunID(fmt.Sprintf("run-%04d", i+1))
		if _, err := wf.StartFakeRun(ctx, engine.FakeRunSpec{
			RunID:        runID,
			ProjectID:    "project-backup-bench",
			SpecDigest:   checkpointBenchSpecDigest,
			PolicyDigest: checkpointBenchPolicyDigest,
		}); err != nil {
			b.Fatalf("StartFakeRun(%s): %v", runID, err)
		}
	}
	var seeded int
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		runs, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		seeded = len(runs)
		return nil
	}); err != nil {
		b.Fatalf("verify seeded runs: %v", err)
	}
	if seeded != checkpointBenchRunCount {
		b.Fatalf("seeded runs = %d, want %d", seeded, checkpointBenchRunCount)
	}
	return &checkpointBenchFixture{
		dir:           iterDir,
		checkpointDir: dbPath + ".checkpoints",
		store:         st,
		files:         files,
	}
}

func measureCheckpointBytes(b *testing.B, dir string) int64 {
	b.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		b.Fatalf("read checkpoint dir: %v", err)
	}
	if len(entries) != 1 || entries[0].IsDir() || entries[0].Name() != checkpointFilename {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		b.Fatalf("checkpoint dir entries = %v, want [%s]", names, checkpointFilename)
	}
	info, err := entries[0].Info()
	if err != nil {
		b.Fatalf("stat checkpoint file %s: %v", entries[0].Name(), err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		b.Fatalf("checkpoint file %s mode=%v size=%d, want non-empty regular file", entries[0].Name(), info.Mode(), info.Size())
	}
	return info.Size()
}

func runCheckpointPass(b *testing.B, root string, timed bool) int64 {
	b.Helper()
	ctx := b.Context()
	f := openCheckpointBenchFixture(b, root)
	if timed {
		b.StartTimer()
	}
	producer, err := f.files.NewProducer(f.store)
	if err != nil {
		b.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		b.Fatalf("Maintain: %v", err)
	}
	health, err := f.store.BackupHealth(ctx)
	if err != nil {
		b.Fatalf("BackupHealth: %v", err)
	}
	if err := health.RequireHealthy(); err != nil {
		b.Fatalf("RequireHealthy: %v", err)
	}
	if timed {
		b.StopTimer()
	}
	size := measureCheckpointBytes(b, f.checkpointDir)
	if err := f.store.Close(); err != nil {
		b.Fatal(err)
	}
	if err := os.RemoveAll(f.dir); err != nil {
		b.Fatal(err)
	}
	return size
}

func BenchmarkCheckpointBackupHealth(b *testing.B) {
	root := b.TempDir()
	_ = runCheckpointPass(b, root, false)
	var totalBytes int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		totalBytes += runCheckpointPass(b, root, true)
	}
	b.ReportMetric(1, "checkpoints/op")
	b.ReportMetric(float64(totalBytes)/float64(b.N), "bytes/op")
}
