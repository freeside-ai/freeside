package store_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type blockingBackupArtifactStore struct {
	entered     chan struct{}
	release     chan struct{}
	enteredOnce sync.Once
}

func (s *blockingBackupArtifactStore) Verify(domain.Digest) (bool, error) {
	s.enteredOnce.Do(func() { close(s.entered) })
	<-s.release
	return true, nil
}

func TestLocalBackupProducerCreatesRefreshesAndVerifiesEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	blobPath := dbPath + ".blobs"
	blobs, err := signet.NewBlobStore(blobPath)
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(blobs, approvedFixtureRecipes(), nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{
		ApprovedRecipes: approvedFixtureRecipes(), BackupHealthSource: source,
	})

	body := "checkpointed artifact"
	digest := domain.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))))
	if _, err := blobs.Put(digest, strings.NewReader(body)); err != nil {
		t.Fatalf("Put blob: %v", err)
	}
	fixtures := newFixtures(t)
	artifact := fixtures.artifact
	artifact.Digest = digest
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutArtifact(ctx, artifact)
	}); err != nil {
		t.Fatalf("PutArtifact: %v", err)
	}

	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	checkpointDir := dbPath + ".checkpoints"
	if err := os.Mkdir(checkpointDir, 0o700); err != nil {
		t.Fatalf("create checkpoint directory: %v", err)
	}
	legacyNames := []string{
		"latest.db", "latest.db-wal", "latest.db-shm",
		"restore-test.db", "restore-test.db-wal", "restore-test.db-shm",
		".latest-stale.db", ".latest-stale.db-wal", ".latest-stale.db-shm",
		".latest-stale.backup",
		".latest.backup-stale.tmp",
		".restore-test-stale.db", ".restore-test-stale.db-wal",
		".restore-test-stale.db-shm",
	}
	seedLegacyPlaintext := func() {
		t.Helper()
		for _, name := range legacyNames {
			if err := os.WriteFile(
				filepath.Join(checkpointDir, name), []byte("legacy credential-bearing bytes"), 0o600,
			); err != nil {
				t.Fatalf("seed legacy backup %s: %v", name, err)
			}
		}
	}
	assertLegacyPlaintextRemoved := func() {
		t.Helper()
		for _, name := range legacyNames {
			if _, err := os.Lstat(filepath.Join(checkpointDir, name)); !os.IsNotExist(err) {
				t.Fatalf("plaintext backup %s remains after encrypted checkpoint: %v", name, err)
			}
		}
	}
	seedLegacyPlaintext()
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	assertHealthyLocalBackup(t, s)

	checkpointPath := filepath.Join(checkpointDir, "latest.backup")
	for path, wantMode := range map[string]os.FileMode{
		checkpointDir: 0o700, checkpointPath: 0o600,
		dbPath + ".backup-encryption.key": 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != wantMode {
			t.Fatalf("%s mode = %04o, want %04o", path, got, wantMode)
		}
	}
	assertLegacyPlaintextRemoved()

	// Simulate a crash after the encrypted checkpoint and restore-test
	// timestamp were published but before legacy cleanup completed. A no-op
	// maintenance pass must retry the idempotent cleanup.
	seedLegacyPlaintext()
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain after interrupted cleanup: %v", err)
	}
	assertLegacyPlaintextRemoved()

	// The other interruption point, after checkpoint publication but before
	// its restore-test timestamp, must also clean up once the test completes.
	if err := store.SetEncryptedCheckpointTimesForTest(files, time.Now(), nil); err != nil {
		t.Fatalf("clear restore-test timestamp: %v", err)
	}
	seedLegacyPlaintext()
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain after interrupted restore test: %v", err)
	}
	assertLegacyPlaintextRemoved()

	oldCheckpoint := time.Now().Add(-store.DefaultLocalRestoreTestRefreshInterval - 24*time.Hour)
	oldRestoreTest := time.Now().Add(-store.DefaultLocalRestoreTestRefreshInterval - time.Hour)
	if err := store.SetEncryptedCheckpointTimesForTest(
		files, oldCheckpoint, &oldRestoreTest,
	); err != nil {
		t.Fatalf("age encrypted checkpoint evidence: %v", err)
	}
	touchedAt := time.Now()
	if err := os.Chtimes(checkpointPath, touchedAt, touchedAt); err != nil {
		t.Fatalf("touch old checkpoint: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain stale evidence: %v", err)
	}
	assertHealthyLocalBackup(t, s)

	contentPath := filepath.Join(blobPath, "sha256-"+strings.TrimPrefix(string(digest), "sha256:"))
	if err := os.WriteFile(contentPath, []byte("corrupt"), 0o600); err != nil {
		t.Fatalf("corrupt blob: %v", err)
	}
	health, err := s.BackupHealth(ctx)
	if err != nil {
		t.Fatalf("BackupHealth with corrupted blob: %v", err)
	}
	if health.ArtifactClosure != domain.BackupHealthUnhealthy {
		t.Fatalf("corrupted blob closure = %q, want unhealthy", health.ArtifactClosure)
	}

	// Refute deletion-before-proof: an invalid encrypted checkpoint must fail
	// before cleanup touches the last legacy fallback.
	legacyFallbackPath := filepath.Join(checkpointDir, "latest.db")
	if err := os.WriteFile(
		legacyFallbackPath, []byte("legacy credential-bearing bytes"), 0o600,
	); err != nil {
		t.Fatalf("seed legacy fallback: %v", err)
	}
	checkpointBody, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned checkpoint path
	if err != nil {
		t.Fatalf("read checkpoint for tamper: %v", err)
	}
	checkpointBody[len(checkpointBody)-1] ^= 0xff
	if err := os.WriteFile( //nolint:gosec // test-owned checkpoint path
		checkpointPath, checkpointBody, 0o600,
	); err != nil {
		t.Fatalf("tamper checkpoint: %v", err)
	}
	if err := producer.Maintain(ctx); err == nil {
		t.Fatal("Maintain accepted a tampered encrypted checkpoint")
	}
	if _, err := os.Lstat(legacyFallbackPath); err != nil {
		t.Fatalf("failed maintenance removed the legacy fallback: %v", err)
	}
}

func TestLocalBackupProducerPreservesFallbackUntilManifestRefreshSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	firstDigest := domain.Digest("sha256:manifest-first")
	secondDigest := domain.Digest("sha256:manifest-second")
	phase := "initial"
	failingRefreshCalls := 0
	extractors := map[string]store.BackupPayloadDigestExtractor{
		"backup.policy-change": func(store.QueueEntry) ([]domain.Digest, error) {
			switch phase {
			case "initial":
				return []domain.Digest{firstDigest}, nil
			case "failing-refresh":
				failingRefreshCalls++
				if failingRefreshCalls == 1 {
					return []domain.Digest{firstDigest, secondDigest}, nil
				}
				return nil, fmt.Errorf("forced manifest refresh failure")
			case "successful-refresh":
				return []domain.Digest{firstDigest, secondDigest}, nil
			default:
				return nil, fmt.Errorf("unexpected extractor phase %q", phase)
			}
		},
	}
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(
		backupArtifactSet{firstDigest: true, secondDigest: true}, nil, extractors)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(
			ctx, "manifest-policy-change", "backup.policy-change", []byte("payload"))
		return err
	}); err != nil {
		t.Fatalf("enqueue durable task: %v", err)
	}
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("initial Maintain: %v", err)
	}

	checkpointDir := dbPath + ".checkpoints"
	checkpointPath := filepath.Join(checkpointDir, "latest.backup")
	initialCheckpoint, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read initial checkpoint: %v", err)
	}
	legacyFallbackPath := filepath.Join(checkpointDir, "latest.db")
	if err := os.WriteFile(
		legacyFallbackPath, []byte("legacy credential-bearing bytes"), 0o600,
	); err != nil {
		t.Fatalf("seed legacy fallback: %v", err)
	}

	phase = "failing-refresh"
	if err := producer.Maintain(ctx); err == nil {
		t.Fatal("Maintain accepted a manifest change whose replacement failed")
	}
	if _, err := os.Lstat(legacyFallbackPath); err != nil {
		t.Fatalf("failed manifest refresh removed the legacy fallback: %v", err)
	}
	failedCheckpoint, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read checkpoint after failed refresh: %v", err)
	}
	if !bytes.Equal(failedCheckpoint, initialCheckpoint) {
		t.Fatal("failed manifest refresh replaced the last encrypted checkpoint")
	}

	phase = "successful-refresh"
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("successful manifest refresh: %v", err)
	}
	if _, err := os.Lstat(legacyFallbackPath); !os.IsNotExist(err) {
		t.Fatalf("validated manifest refresh left the legacy fallback: %v", err)
	}
	refreshedCheckpoint, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read refreshed checkpoint: %v", err)
	}
	if bytes.Equal(refreshedCheckpoint, initialCheckpoint) {
		t.Fatal("manifest policy change did not replace the encrypted checkpoint")
	}
	assertHealthyLocalBackup(t, s)
}

func TestLocalBackupProducerRejectsWidenedDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	checkpointDir := dbPath + ".checkpoints"
	if err := os.Mkdir(checkpointDir, 0o700); err != nil {
		t.Fatalf("create checkpoint directory: %v", err)
	}
	if err := os.Chmod(checkpointDir, 0o755); err != nil { //nolint:gosec // deliberately widened adversarial fixture
		t.Fatalf("widen checkpoint directory: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{})
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(context.Background()); err == nil {
		t.Fatal("Maintain accepted a group/world-readable checkpoint directory")
	}
	if _, err := os.Stat(filepath.Join(checkpointDir, "latest.backup")); !os.IsNotExist(err) {
		t.Fatalf("rejected directory produced a checkpoint: %v", err)
	}
}

func TestLocalBackupHealthPinsCheckpointAndRestoreGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	artifacts := &blockingBackupArtifactStore{
		entered: make(chan struct{}), release: make(chan struct{}),
	}
	source, err := files.NewCheckpointHealthSource(
		artifacts, approvedFixtureRecipes(), nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{
		ApprovedRecipes: approvedFixtureRecipes(), BackupHealthSource: source,
	})
	fixture := newFixtures(t).artifact
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutArtifact(ctx, fixture)
	}); err != nil {
		t.Fatalf("PutArtifact: %v", err)
	}
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("initial Maintain: %v", err)
	}

	checkpointDir := dbPath + ".checkpoints"
	checkpointPath := filepath.Join(checkpointDir, "latest.backup")
	oldCheckpoint := time.Now().Add(-store.DefaultLocalCheckpointRefreshInterval - time.Hour)
	oldRestore := oldCheckpoint.Add(time.Hour)
	if err := store.SetEncryptedCheckpointTimesForTest(
		files, oldCheckpoint, &oldRestore,
	); err != nil {
		t.Fatalf("age encrypted checkpoint: %v", err)
	}
	before, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned checkpoint path
	if err != nil {
		t.Fatalf("read checkpoint before concurrent refresh: %v", err)
	}

	healthDone := make(chan error, 1)
	current := backupHealthContext(t, s)
	go func() {
		_, err := source.BackupHealth(ctx, current)
		healthDone <- err
	}()
	<-artifacts.entered

	maintainDone := make(chan error, 1)
	go func() { maintainDone <- producer.Maintain(ctx) }()
	select {
	case err := <-maintainDone:
		t.Fatalf("producer finished while health held its generation lease: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	during, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned checkpoint path
	if err != nil {
		t.Fatalf("read checkpoint during concurrent refresh: %v", err)
	}
	if !bytes.Equal(during, before) {
		t.Fatal("producer replaced checkpoint while health evaluation held its generation lease")
	}

	close(artifacts.release)
	if err := <-healthDone; err != nil {
		t.Fatalf("concurrent BackupHealth: %v", err)
	}
	if err := <-maintainDone; err != nil {
		t.Fatalf("concurrent Maintain: %v", err)
	}
	assertHealthyLocalBackup(t, s)
}

// A downgrade past a durable row a newer daemon wrote must leave every caller
// working: maintenance reports the gap instead of failing the daemon, no
// checkpoint claims a closure it could not compute, unattended admission is
// refused while the gap holds, and the upgrade that repairs it needs no
// operator step (#430).
func TestLocalBackupProducerReportsUnreadableDurableRowAndRecovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	payloadDigest := domain.Digest("sha256:durable-task-payload")
	upgraded := true
	extractors := map[string]store.BackupPayloadDigestExtractor{
		"backup.marker": func(store.QueueEntry) ([]domain.Digest, error) {
			if !upgraded {
				return nil, fmt.Errorf("unsupported marker version 2")
			}
			return []domain.Digest{payloadDigest}, nil
		},
	}
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(
		backupArtifactSet{payloadDigest: true}, nil, extractors)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain before the unreadable row: %v", err)
	}
	assertHealthyLocalBackup(t, s)
	checkpointPath := filepath.Join(dbPath+".checkpoints", "latest.backup")
	provenCheckpoint, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read proven checkpoint: %v", err)
	}

	// The row lands after that checkpoint, so the checkpoint on disk stays
	// verifiable: only the live database holds something this binary cannot
	// describe, and the closure dimension alone must carry the refusal.
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "marker-1", "backup.marker", []byte("payload"))
		return err
	}); err != nil {
		t.Fatalf("enqueue durable task: %v", err)
	}
	upgraded = false
	err = producer.Maintain(ctx)
	if !errors.Is(err, store.ErrBackupClosureIncomplete) {
		t.Fatalf("Maintain = %v, want ErrBackupClosureIncomplete", err)
	}
	if !errors.Is(err, domain.ErrArtifactClosureIncomplete) {
		t.Fatalf("Maintain = %v, want the admission boundary's closure refusal", err)
	}
	retained, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read checkpoint after the unreadable row: %v", err)
	}
	if !bytes.Equal(retained, provenCheckpoint) {
		t.Fatal("an uncomputable closure replaced the last proven checkpoint")
	}
	health, err := s.BackupHealth(ctx)
	if err != nil {
		t.Fatalf("BackupHealth with an unreadable durable row: %v", err)
	}
	if health.ArtifactClosure != domain.BackupHealthUnhealthy {
		t.Fatalf("closure = %q, want unhealthy", health.ArtifactClosure)
	}
	if health.Encryption != domain.BackupHealthHealthy {
		t.Fatalf("encryption = %q, want the retained checkpoint still proven", health.Encryption)
	}
	if err := health.RequireHealthy(); !errors.Is(err, domain.ErrArtifactClosureIncomplete) {
		t.Fatalf("unattended admission = %v, want the closure refusal", err)
	}

	// Restarting the same binary re-establishes the same verdict rather than
	// inheriting a wedge, so the daemon that cannot read the row still runs.
	restartedFiles, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles after restart: %v", err)
	}
	restartedSource, err := restartedFiles.NewCheckpointHealthSource(
		backupArtifactSet{payloadDigest: true}, nil, extractors)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource after restart: %v", err)
	}
	restartedProducer, err := restartedFiles.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer after restart: %v", err)
	}
	if err := restartedProducer.Maintain(ctx); !errors.Is(err, store.ErrBackupClosureIncomplete) {
		t.Fatalf("Maintain after restart = %v, want ErrBackupClosureIncomplete", err)
	}
	restartedHealth, err := restartedSource.BackupHealth(ctx, backupHealthContext(t, s))
	if err != nil {
		t.Fatalf("BackupHealth after restart: %v", err)
	}
	if restartedHealth.ArtifactClosure != domain.BackupHealthUnhealthy {
		t.Fatalf("closure after restart = %q, want unhealthy", restartedHealth.ArtifactClosure)
	}

	upgraded = true
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain after the row becomes readable: %v", err)
	}
	if _, err := os.Lstat(checkpointPath); err != nil {
		t.Fatalf("readable durable row produced no checkpoint: %v", err)
	}
	assertHealthyLocalBackup(t, s)
}

// A stored checkpoint holding a row this binary cannot read is unusable even
// when its manifest still compares equal: the skipped row may contribute no
// digest the rest of the scan lacks, so equality proves nothing. A daemon that
// can read the live database repairs it instead of carrying it (#430).
func TestLocalBackupProducerReplacesACheckpointItCannotVerify(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(backupArtifactSet{}, nil, nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	assertHealthyLocalBackup(t, s)

	// The row exists only in the checkpoint, and contributes nothing to the
	// manifest that checkpoint already carries, so the digest comparison alone
	// cannot tell that the scan skipped it.
	if err := store.MutateEncryptedCheckpointForTest(ctx, files,
		`INSERT INTO outbox (idempotency_key, kind, payload, created_at)
		 VALUES ('future-1', 'backup.kind-this-binary-lacks', x'00', ?)`,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert an unreadable row into the checkpoint: %v", err)
	}
	checkpointPath := filepath.Join(dbPath+".checkpoints", "latest.backup")
	unverifiable, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read unverifiable checkpoint: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain over an unverifiable checkpoint: %v", err)
	}
	repaired, err := os.ReadFile(checkpointPath) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read repaired checkpoint: %v", err)
	}
	if bytes.Equal(repaired, unverifiable) {
		t.Fatal("maintenance kept a checkpoint whose closure it could not compute")
	}
	assertHealthyLocalBackup(t, s)
}

// Startup admits work before it maintains backup evidence (orphan
// reconciliation resumes writers through the unattended admission gate), so a
// file set with a live database behind it must refuse the closure until a pass
// has actually scanned that database. Answering from a valid pre-downgrade
// checkpoint would open the gate this unit exists to hold (#430).
func TestLocalBackupProducerRefusesClosureUntilItScansTheLiveStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(backupArtifactSet{}, nil, nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	assertHealthyLocalBackup(t, s)

	// The daemon restarts: the proven checkpoint is still on disk, and on its
	// own it answers healthy, which is exactly the answer that must not reach
	// the admission gate before this process has read the live outbox.
	state, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	schemaVersion, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	current := store.BackupHealthContext{ServerState: state, SchemaVersion: schemaVersion}
	restarted, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles after restart: %v", err)
	}
	restartedSource, err := restarted.NewCheckpointHealthSource(backupArtifactSet{}, nil, nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource after restart: %v", err)
	}
	evidenceOnly, err := restartedSource.BackupHealth(ctx, current)
	if err != nil {
		t.Fatalf("BackupHealth without a producer: %v", err)
	}
	if evidenceOnly.ArtifactClosure != domain.BackupHealthHealthy {
		t.Fatalf("checkpoint-only closure = %q, want healthy; the fixture no longer "+
			"reproduces the ordering the guard below closes", evidenceOnly.ArtifactClosure)
	}
	if _, err := restarted.NewProducer(s); err != nil {
		t.Fatalf("NewProducer after restart: %v", err)
	}
	unscanned, err := restartedSource.BackupHealth(ctx, current)
	if err != nil {
		t.Fatalf("BackupHealth before the first pass: %v", err)
	}
	if unscanned.ArtifactClosure != domain.BackupHealthUnhealthy {
		t.Fatalf("unscanned closure = %q, want unhealthy", unscanned.ArtifactClosure)
	}
}

func TestLocalBackupProducerReportsAnUnregisteredDurableKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(backupArtifactSet{}, nil, nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(
			ctx, "future-1", "backup.kind-this-binary-lacks", []byte("payload"))
		return err
	}); err != nil {
		t.Fatalf("enqueue durable task: %v", err)
	}
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	// Deletion before proof: a pass that proves no checkpoint must leave the
	// last legacy fallback in place, exactly as a failed inspection does.
	checkpointDir := dbPath + ".checkpoints"
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatalf("create checkpoint directory: %v", err)
	}
	legacyFallbackPath := filepath.Join(checkpointDir, "latest.db")
	if err := os.WriteFile(
		legacyFallbackPath, []byte("legacy credential-bearing bytes"), 0o600,
	); err != nil {
		t.Fatalf("seed legacy fallback: %v", err)
	}
	err = producer.Maintain(ctx)
	if !errors.Is(err, store.ErrBackupClosureIncomplete) {
		t.Fatalf("Maintain = %v, want ErrBackupClosureIncomplete", err)
	}
	if !strings.Contains(err.Error(), "backup.kind-this-binary-lacks") {
		t.Fatalf("Maintain = %v, want the unreadable row named", err)
	}
	if _, err := os.Lstat(legacyFallbackPath); err != nil {
		t.Fatalf("an unprovable pass removed the legacy fallback: %v", err)
	}
	if _, err := os.Lstat(
		filepath.Join(dbPath+".checkpoints", "latest.backup")); !os.IsNotExist(err) {
		t.Fatalf("an unregistered kind produced a checkpoint: %v", err)
	}
	health, err := s.BackupHealth(ctx)
	if err != nil {
		t.Fatalf("BackupHealth with an unregistered durable kind: %v", err)
	}
	if health.ArtifactClosure != domain.BackupHealthUnhealthy {
		t.Fatalf("closure = %q, want unhealthy", health.ArtifactClosure)
	}
	if err := health.RequireHealthy(); err == nil {
		t.Fatal("unattended admission stayed open with an unreadable durable row")
	}
}

func assertHealthyLocalBackup(t *testing.T, s *store.Store) {
	t.Helper()
	health, err := s.BackupHealth(context.Background())
	if err != nil {
		t.Fatalf("BackupHealth: %v", err)
	}
	want := healthyBackupHealth()
	if health != want {
		t.Fatalf("BackupHealth = %+v, want %+v", health, want)
	}
}

func TestLocalBackupRefreshIntervalsLeaveHalfTheirWindowForRecovery(t *testing.T) {
	t.Parallel()
	if got := 2 * store.DefaultLocalCheckpointRefreshInterval; got != store.DefaultLocalCheckpointMaxAge {
		t.Fatalf("checkpoint refresh doubled = %v, want the max age %v",
			got, store.DefaultLocalCheckpointMaxAge)
	}
	if got := 2 * store.DefaultLocalRestoreTestRefreshInterval; got != store.DefaultLocalRestoreTestMaxAge {
		t.Fatalf("restore-test refresh doubled = %v, want the max age %v",
			got, store.DefaultLocalRestoreTestMaxAge)
	}
}

func TestLocalBackupProducerNamesTheFirstUnreadableRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(backupArtifactSet{}, nil, nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	for _, row := range []struct{ key, kind string }{
		{"first-1", "backup.first-unknown-kind"},
		{"second-1", "backup.second-unknown-kind"},
	} {
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, _, err := tx.EnqueueOutbox(ctx, row.key, row.kind, []byte("payload"))
			return err
		}); err != nil {
			t.Fatalf("enqueue %s: %v", row.key, err)
		}
	}
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	err = producer.Maintain(ctx)
	if !errors.Is(err, store.ErrBackupClosureIncomplete) {
		t.Fatalf("Maintain = %v, want ErrBackupClosureIncomplete", err)
	}
	if !strings.Contains(err.Error(), "backup.first-unknown-kind") {
		t.Fatalf("Maintain = %v, want the first unreadable row named", err)
	}
	if strings.Contains(err.Error(), "backup.second-unknown-kind") {
		t.Fatalf("Maintain = %v, want only the first unreadable row named", err)
	}
}

func TestLocalBackupProducerTreatsAnUnreconstructableOutboxRowAsAGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	payloadDigest := domain.Digest("sha256:durable-task-payload")
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(backupArtifactSet{payloadDigest: true}, nil,
		map[string]store.BackupPayloadDigestExtractor{
			"backup.marker": func(store.QueueEntry) ([]domain.Digest, error) {
				return []domain.Digest{payloadDigest}, nil
			},
		})
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "marker-1", "backup.marker", []byte("payload"))
		return err
	}); err != nil {
		t.Fatalf("enqueue durable task: %v", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := db.ExecContext(ctx,
		`UPDATE outbox SET status = 'status-from-a-newer-daemon' WHERE idempotency_key = 'marker-1'`)
	if err := errors.Join(execErr, db.Close()); err != nil {
		t.Fatalf("write a status this binary cannot read: %v", err)
	}
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	err = producer.Maintain(ctx)
	if !errors.Is(err, store.ErrBackupClosureIncomplete) {
		t.Fatalf("Maintain = %v, want ErrBackupClosureIncomplete", err)
	}
	health, err := s.BackupHealth(ctx)
	if err != nil {
		t.Fatalf("BackupHealth with an unreconstructable row: %v", err)
	}
	if health.ArtifactClosure != domain.BackupHealthUnhealthy {
		t.Fatalf("closure = %q, want unhealthy", health.ArtifactClosure)
	}
}

func TestLocalBackupProducerRunSurvivesAClosureGapAndStopsOnOtherFailures(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dbPath := filepath.Join(t.TempDir(), "freeside.db")
		files, err := store.NewDefaultLocalBackupFiles(dbPath)
		if err != nil {
			t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
		}
		source, err := files.NewCheckpointHealthSource(backupArtifactSet{}, nil, nil)
		if err != nil {
			t.Fatalf("NewCheckpointHealthSource: %v", err)
		}
		s := openStoreAt(t, dbPath, store.Options{BackupHealthSource: source})
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, _, err := tx.EnqueueOutbox(
				ctx, "future-1", "backup.kind-this-binary-lacks", []byte("payload"))
			return err
		}); err != nil {
			t.Fatalf("enqueue durable task: %v", err)
		}
		producer, err := files.NewProducer(s)
		if err != nil {
			t.Fatalf("NewProducer: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- producer.Run(ctx) }()

		time.Sleep(3 * store.DefaultLocalBackupPollInterval)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("Run returned %v on a closure gap, want it to keep running", err)
		default:
		}

		if err := os.Chmod(dbPath+".checkpoints", 0o755); err != nil { //nolint:gosec // deliberately widened adversarial fixture
			t.Fatalf("widen checkpoint directory: %v", err)
		}
		time.Sleep(store.DefaultLocalBackupPollInterval)
		synctest.Wait()
		select {
		case err := <-done:
			if err == nil || errors.Is(err, store.ErrBackupClosureIncomplete) {
				t.Fatalf("Run = %v, want the widened directory reported", err)
			}
		default:
			t.Fatal("Run kept running past a failure that is not a closure gap")
		}
	})
}

func TestLocalBackupProducerRunReturnsNilWhenCanceled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		dbPath := filepath.Join(t.TempDir(), "freeside.db")
		s := openStoreAt(t, dbPath, store.Options{})
		files, err := store.NewDefaultLocalBackupFiles(dbPath)
		if err != nil {
			t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
		}
		producer, err := files.NewProducer(s)
		if err != nil {
			t.Fatalf("NewProducer: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- producer.Run(ctx) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatalf("Run after cancel = %v, want nil", err)
		}
	})
}

func TestLocalBackupProducerCreatesAnOwnerOnlyCheckpointDirectory(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	blobs, err := signet.NewBlobStore(dbPath + ".blobs")
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	files, err := store.NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	source, err := files.NewCheckpointHealthSource(blobs, approvedFixtureRecipes(), nil)
	if err != nil {
		t.Fatalf("NewCheckpointHealthSource: %v", err)
	}
	s := openStoreAt(t, dbPath, store.Options{
		ApprovedRecipes: approvedFixtureRecipes(), BackupHealthSource: source,
	})
	producer, err := files.NewProducer(s)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	if err := producer.Maintain(t.Context()); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	info, err := os.Stat(dbPath + ".checkpoints")
	if err != nil {
		t.Fatalf("stat checkpoint directory: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("checkpoint directory mode = %04o, want 0700", got)
	}
}
