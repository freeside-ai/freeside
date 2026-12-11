package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type toggleBackupArtifacts struct {
	ok    atomic.Bool
	calls atomic.Int64
}

func (a *toggleBackupArtifacts) Verify(domain.Digest) (bool, error) {
	a.calls.Add(1)
	return a.ok.Load(), nil
}

type memoCheckpointFixture struct {
	ctx         context.Context
	files       *LocalBackupFiles
	source      *encryptedCheckpointHealthSource
	live        *Store
	producer    *LocalBackupProducer
	inspections *atomic.Int64
}

func wrapCheckpointInspectionCounter(
	t *testing.T, source BackupHealthSource,
) (*encryptedCheckpointHealthSource, *atomic.Int64) {
	t.Helper()
	concrete, ok := source.(*encryptedCheckpointHealthSource)
	if !ok {
		t.Fatalf("source has type %T, want *encryptedCheckpointHealthSource", source)
	}
	var count atomic.Int64
	delegate := concrete.inspectBody
	concrete.inspectBody = func(
		ctx context.Context,
		expectedSchemaVersion int,
		body, key []byte,
		collectDigests bool,
		approvedRecipes map[domain.Digest]bool,
		payloadExtractors map[string]BackupPayloadDigestExtractor,
	) (backupDatabaseSnapshot, domain.BackupCheckpoint, bool, error) {
		count.Add(1)
		return delegate(
			ctx,
			expectedSchemaVersion,
			body,
			key,
			collectDigests,
			approvedRecipes,
			payloadExtractors,
		)
	}
	return concrete, &count
}

func newMemoCheckpointFixture(
	t *testing.T,
	artifacts BackupArtifactStore,
	approved map[domain.Digest]bool,
	extractors map[string]BackupPayloadDigestExtractor,
	now func() time.Time,
) memoCheckpointFixture {
	t.Helper()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	files, err := NewDefaultLocalBackupFiles(dbPath)
	if err != nil {
		t.Fatalf("NewDefaultLocalBackupFiles: %v", err)
	}
	if artifacts == nil {
		artifacts = schemaCheckpointArtifacts{}
	}
	files.artifacts = artifacts
	files.approvedRecipes = backupApprovedRecipes(approved)
	files.payloadExtractors = extractors

	rawSource, err := newEncryptedCheckpointHealthSource(LocalCheckpointHealthOptions{
		Artifacts:         artifacts,
		ApprovedRecipes:   approved,
		PayloadExtractors: extractors,
		Now:               now,
	}, files)
	if err != nil {
		t.Fatalf("newEncryptedCheckpointHealthSource: %v", err)
	}
	source, inspections := wrapCheckpointInspectionCounter(t, rawSource)
	live := openTemplateStoreAt(t, dbPath, Options{
		ApprovedRecipes:    approved,
		BackupHealthSource: source,
	})
	t.Cleanup(func() {
		if err := live.Close(); err != nil {
			t.Errorf("close live store: %v", err)
		}
	})
	producer, err := files.NewProducer(live)
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	return memoCheckpointFixture{
		ctx:         ctx,
		files:       files,
		source:      source,
		live:        live,
		producer:    producer,
		inspections: inspections,
	}
}

func allHealthyBackupHealth() domain.BackupHealth {
	return domain.BackupHealth{
		Encryption:         domain.BackupHealthHealthy,
		CheckpointCurrency: domain.BackupHealthHealthy,
		ArtifactClosure:    domain.BackupHealthHealthy,
		RestoreTestAge:     domain.BackupHealthHealthy,
	}
}

func TestEncryptedCheckpointMemoReusesAndInvalidates(t *testing.T) {
	t.Parallel()

	base := newMemoCheckpointFixture(t, nil, nil, nil, nil)
	if err := base.producer.Maintain(base.ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	current := schemaTestBackupHealthContext(t, base.ctx, base.live)
	first, err := base.source.BackupHealth(base.ctx, current)
	if err != nil {
		t.Fatalf("first BackupHealth: %v", err)
	}
	second, err := base.source.BackupHealth(base.ctx, current)
	if err != nil {
		t.Fatalf("second BackupHealth: %v", err)
	}
	if first != allHealthyBackupHealth() || second != first {
		t.Fatalf("BackupHealth = %+v / %+v, want %+v", first, second, allHealthyBackupHealth())
	}
	if got := base.inspections.Load(); got != 1 {
		t.Fatalf("inspections across two unchanged calls = %d, want 1", got)
	}

	cases := []struct {
		name            string
		mutate          func(t *testing.T, f memoCheckpointFixture, cur *BackupHealthContext)
		wantHealth      domain.BackupHealth
		wantInspections int64
		recheck         func(t *testing.T, f memoCheckpointFixture, cur BackupHealthContext)
	}{
		{
			name: "rewrite",
			mutate: func(t *testing.T, f memoCheckpointFixture, _ *BackupHealthContext) {
				t.Helper()
				tested := time.Now().UTC().Add(-time.Minute)
				if err := SetEncryptedCheckpointTimesForTest(f.files, tested, &tested); err != nil {
					t.Fatalf("SetEncryptedCheckpointTimesForTest: %v", err)
				}
			},
			wantHealth:      allHealthyBackupHealth(),
			wantInspections: 2,
			recheck: func(t *testing.T, f memoCheckpointFixture, cur BackupHealthContext) {
				t.Helper()
				again, err := f.source.BackupHealth(f.ctx, cur)
				if err != nil {
					t.Fatalf("post-rewrite cached BackupHealth: %v", err)
				}
				if again != allHealthyBackupHealth() {
					t.Fatalf("post-rewrite cached health = %+v, want healthy", again)
				}
				if got := f.inspections.Load(); got != 2 {
					t.Fatalf("post-rewrite cached inspections = %d, want 2", got)
				}
			},
		},
		{
			name: "touch unchanged bytes",
			mutate: func(t *testing.T, f memoCheckpointFixture, _ *BackupHealthContext) {
				t.Helper()
				touched := time.Now().UTC().Add(5 * time.Second)
				if err := os.Chtimes(f.files.checkpointPath, touched, touched); err != nil {
					t.Fatalf("Chtimes: %v", err)
				}
			},
			wantHealth:      allHealthyBackupHealth(),
			wantInspections: 2,
		},
		{
			name: "truncate in place",
			mutate: func(t *testing.T, f memoCheckpointFixture, _ *BackupHealthContext) {
				t.Helper()
				if err := os.Truncate(f.files.checkpointPath, 16); err != nil {
					t.Fatalf("Truncate: %v", err)
				}
			},
			wantHealth:      unhealthyBackupHealth(),
			wantInspections: 2,
			recheck: func(t *testing.T, f memoCheckpointFixture, cur BackupHealthContext) {
				t.Helper()
				again, err := f.source.BackupHealth(f.ctx, cur)
				if err != nil {
					t.Fatalf("repeat BackupHealth on truncated file: %v", err)
				}
				if again != unhealthyBackupHealth() {
					t.Fatalf("repeat truncated health = %+v, want unhealthy", again)
				}
				if got := f.inspections.Load(); got != 3 {
					t.Fatalf("repeat truncated inspections = %d, want 3 (errors must not memoize)", got)
				}
			},
		},
		{
			name: "corrupt bytes preserving mtime",
			mutate: func(t *testing.T, f memoCheckpointFixture, _ *BackupHealthContext) {
				t.Helper()
				info, err := os.Stat(f.files.checkpointPath)
				if err != nil {
					t.Fatalf("Stat: %v", err)
				}
				body, err := os.ReadFile(f.files.checkpointPath)
				if err != nil {
					t.Fatalf("ReadFile: %v", err)
				}
				idx := len(body) / 2
				body[idx] ^= 0x01
				file, err := os.OpenFile(f.files.checkpointPath, os.O_WRONLY, 0)
				if err != nil {
					t.Fatalf("OpenFile: %v", err)
				}
				if _, err := file.WriteAt(body, 0); err != nil {
					_ = file.Close()
					t.Fatalf("WriteAt: %v", err)
				}
				if err := file.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				if err := os.Chtimes(f.files.checkpointPath, info.ModTime(), info.ModTime()); err != nil {
					t.Fatalf("restore Chtimes: %v", err)
				}
			},
			wantHealth:      unhealthyBackupHealth(),
			wantInspections: 2,
		},
		{
			name: "remove",
			mutate: func(t *testing.T, f memoCheckpointFixture, _ *BackupHealthContext) {
				t.Helper()
				if err := os.Remove(f.files.checkpointPath); err != nil {
					t.Fatalf("Remove: %v", err)
				}
			},
			wantHealth:      unhealthyBackupHealth(),
			wantInspections: 1,
		},
		{
			name: "stale schema version",
			mutate: func(_ *testing.T, _ memoCheckpointFixture, cur *BackupHealthContext) {
				cur.SchemaVersion++
			},
			wantHealth:      unhealthyBackupHealth(),
			wantInspections: 2,
			recheck: func(t *testing.T, f memoCheckpointFixture, cur BackupHealthContext) {
				t.Helper()
				cur.SchemaVersion--
				recovered, err := f.source.BackupHealth(f.ctx, cur)
				if err != nil {
					t.Fatalf("BackupHealth after miss dropped memo: %v", err)
				}
				if recovered != allHealthyBackupHealth() {
					t.Fatalf("recovered health = %+v, want healthy", recovered)
				}
				if got := f.inspections.Load(); got != 3 {
					t.Fatalf("inspections after miss = %d, want 3 (miss must drop old entry)", got)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMemoCheckpointFixture(t, nil, nil, nil, nil)
			if err := f.producer.Maintain(f.ctx); err != nil {
				t.Fatalf("Maintain: %v", err)
			}
			cur := schemaTestBackupHealthContext(t, f.ctx, f.live)
			warm, err := f.source.BackupHealth(f.ctx, cur)
			if err != nil || warm != allHealthyBackupHealth() {
				t.Fatalf("warm BackupHealth = %+v, %v", warm, err)
			}
			if got := f.inspections.Load(); got != 1 {
				t.Fatalf("warm inspections = %d, want 1", got)
			}

			tc.mutate(t, f, &cur)
			got, err := f.source.BackupHealth(f.ctx, cur)
			if err != nil {
				t.Fatalf("BackupHealth: %v", err)
			}
			if got != tc.wantHealth {
				t.Fatalf("BackupHealth = %+v, want %+v", got, tc.wantHealth)
			}
			if count := f.inspections.Load(); count != tc.wantInspections {
				t.Fatalf("inspections = %d, want %d", count, tc.wantInspections)
			}
			if tc.recheck != nil {
				tc.recheck(t, f, cur)
			}
		})
	}
}

func TestEncryptedCheckpointMemoKeepsLiveChecksActiveOnHit(t *testing.T) {
	t.Parallel()

	artifacts := &toggleBackupArtifacts{}
	artifacts.ok.Store(true)
	clockNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return clockNow }
	f := newMemoCheckpointFixture(t, artifacts, nil, nil, nowFn)
	f.producer.now = nowFn

	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID:     "memo-live-artifact",
		Type:   domain.ArtifactKindSpecification,
		Digest: domain.Digest("sha256:memo-live-artifact"),
		Provenance: domain.Provenance{
			ProducerClass:        domain.ProducerAgent,
			ProducerInvocationID: "inv-memo-live",
			HeadBinding:          domain.HeadIndependent,
			SensitivityClass:     domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType:    domain.EvidenceMediaTextMarkdown,
			SizeBytes:    1,
			CreatedAt:    clockNow,
			Source:       domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, map[domain.Digest]bool{})
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}
	if err := f.live.Write(f.ctx, func(tx *WriteTx) error {
		return tx.PutArtifact(f.ctx, artifact)
	}); err != nil {
		t.Fatalf("PutArtifact: %v", err)
	}
	if err := f.producer.Maintain(f.ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	current := schemaTestBackupHealthContext(t, f.ctx, f.live)

	initial, err := f.source.BackupHealth(f.ctx, current)
	if err != nil || initial != allHealthyBackupHealth() {
		t.Fatalf("initial BackupHealth = %+v, %v", initial, err)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("initial inspections = %d, want 1", got)
	}

	f.files.liveClosureGap.Store(true)
	gapHealth, err := f.source.BackupHealth(f.ctx, current)
	if err != nil {
		t.Fatalf("liveClosureGap BackupHealth: %v", err)
	}
	wantGap := allHealthyBackupHealth()
	wantGap.ArtifactClosure = domain.BackupHealthUnhealthy
	if gapHealth != wantGap {
		t.Fatalf("liveClosureGap health = %+v, want %+v", gapHealth, wantGap)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("liveClosureGap inspections = %d, want 1", got)
	}
	f.files.liveClosureGap.Store(false)

	verifyBefore := artifacts.calls.Load()
	artifacts.ok.Store(false)
	verifyHealth, err := f.source.BackupHealth(f.ctx, current)
	if err != nil {
		t.Fatalf("artifact Verify=false BackupHealth: %v", err)
	}
	if verifyHealth != wantGap {
		t.Fatalf("artifact Verify=false health = %+v, want %+v", verifyHealth, wantGap)
	}
	if artifacts.calls.Load() <= verifyBefore {
		t.Fatalf("artifact Verify was not called on memo hit")
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("artifact Verify=false inspections = %d, want 1", got)
	}
	artifacts.ok.Store(true)

	mismatchedEpoch := current
	mismatchedEpoch.SyncEpoch = "different-sync-epoch"
	epochHealth, err := f.source.BackupHealth(f.ctx, mismatchedEpoch)
	if err != nil {
		t.Fatalf("sync epoch mismatch BackupHealth: %v", err)
	}
	wantStaleCheckpoint := allHealthyBackupHealth()
	wantStaleCheckpoint.CheckpointCurrency = domain.BackupHealthUnhealthy
	if epochHealth != wantStaleCheckpoint {
		t.Fatalf("sync epoch mismatch health = %+v, want %+v", epochHealth, wantStaleCheckpoint)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("sync epoch mismatch inspections = %d, want 1", got)
	}

	clockNow = clockNow.Add(DefaultLocalCheckpointMaxAge + time.Minute)
	agedCheckpoint, err := f.source.BackupHealth(f.ctx, current)
	if err != nil {
		t.Fatalf("aged checkpoint BackupHealth: %v", err)
	}
	if agedCheckpoint != wantStaleCheckpoint {
		t.Fatalf("aged checkpoint health = %+v, want %+v", agedCheckpoint, wantStaleCheckpoint)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("aged checkpoint inspections = %d, want 1", got)
	}

	clockNow = clockNow.Add(DefaultLocalRestoreTestMaxAge + time.Minute)
	agedRestore, err := f.source.BackupHealth(f.ctx, current)
	if err != nil {
		t.Fatalf("aged restore BackupHealth: %v", err)
	}
	wantAgedBoth := wantStaleCheckpoint
	wantAgedBoth.RestoreTestAge = domain.BackupHealthUnhealthy
	if agedRestore != wantAgedBoth {
		t.Fatalf("aged restore health = %+v, want %+v", agedRestore, wantAgedBoth)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("aged restore inspections = %d, want 1", got)
	}

	cancelledCtx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := f.source.BackupHealth(cancelledCtx, current); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled hit BackupHealth err = %v, want context.Canceled", err)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("cancelled hit inspections = %d, want 1", got)
	}
}

func TestEncryptedCheckpointMemoIsolatesSources(t *testing.T) {
	t.Parallel()

	recipe := domain.Digest("sha256:memo-approved-recipe")
	approved := map[domain.Digest]bool{recipe: true}
	outboxDigest := domain.Digest("sha256:memo-outbox-digest")
	extractors := map[string]BackupPayloadDigestExtractor{
		"memo.event": func(QueueEntry) ([]domain.Digest, error) {
			return []domain.Digest{outboxDigest}, nil
		},
	}

	f := newMemoCheckpointFixture(t, schemaCheckpointArtifacts{}, approved, extractors, nil)
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID:     "memo-scoped-artifact",
		Type:   domain.ArtifactKindVerifyLog,
		Digest: domain.Digest("sha256:memo-scoped-artifact"),
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-memo-scoped",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            "cafebabe",
			VerificationRecipeDigest: &recipe,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType:    domain.EvidenceMediaTextPlain,
			SizeBytes:    1,
			CreatedAt:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Source:       domain.EvidenceSourceRun,
			Availability: domain.EvidenceAvailable,
		},
	}, approved)
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}
	if err := f.live.Write(f.ctx, func(tx *WriteTx) error {
		return tx.PutArtifact(f.ctx, artifact)
	}); err != nil {
		t.Fatalf("PutArtifact: %v", err)
	}
	if err := f.live.WriteInternal(f.ctx, func(tx *InternalTx) error {
		_, _, err := tx.EnqueueOutbox(f.ctx, "memo-outbox-1", "memo.event", []byte(`{}`))
		return err
	}); err != nil {
		t.Fatalf("EnqueueOutbox: %v", err)
	}
	if err := f.producer.Maintain(f.ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	current := schemaTestBackupHealthContext(t, f.ctx, f.live)

	primaryHealth, err := f.source.BackupHealth(f.ctx, current)
	if err != nil || primaryHealth != allHealthyBackupHealth() {
		t.Fatalf("primary BackupHealth = %+v, %v", primaryHealth, err)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("primary inspections = %d, want 1", got)
	}

	rawNarrow, err := f.files.NewScopedCheckpointHealthSource(nil)
	if err != nil {
		t.Fatalf("NewScopedCheckpointHealthSource(nil): %v", err)
	}
	narrowSource, narrowInspections := wrapCheckpointInspectionCounter(t, rawNarrow)
	if _, err := narrowSource.BackupHealth(f.ctx, current); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("narrow scoped BackupHealth err = %v, want ErrPublishEligibleInconsistent", err)
	}
	if got := narrowInspections.Load(); got != 1 {
		t.Fatalf("narrow scoped inspections = %d, want 1", got)
	}

	rawMatching, err := f.files.NewScopedCheckpointHealthSource(approved)
	if err != nil {
		t.Fatalf("NewScopedCheckpointHealthSource(approved): %v", err)
	}
	matchingSource, matchingInspections := wrapCheckpointInspectionCounter(t, rawMatching)
	matchingHealth, err := matchingSource.BackupHealth(f.ctx, current)
	if err != nil || matchingHealth != allHealthyBackupHealth() {
		t.Fatalf("matching scoped BackupHealth = %+v, %v", matchingHealth, err)
	}
	if got := matchingInspections.Load(); got != 1 {
		t.Fatalf("matching scoped inspections = %d, want 1", got)
	}

	rawNoExtractors, err := newEncryptedCheckpointHealthSource(LocalCheckpointHealthOptions{
		Artifacts:       schemaCheckpointArtifacts{},
		ApprovedRecipes: approved,
	}, f.files)
	if err != nil {
		t.Fatalf("newEncryptedCheckpointHealthSource(no extractors): %v", err)
	}
	noExtractorSource, noExtractorInspections := wrapCheckpointInspectionCounter(t, rawNoExtractors)
	noExtractorHealth, err := noExtractorSource.BackupHealth(f.ctx, current)
	if err != nil {
		t.Fatalf("no-extractor BackupHealth: %v", err)
	}
	if noExtractorHealth != unhealthyBackupHealth() {
		t.Fatalf("no-extractor BackupHealth = %+v, want unhealthy", noExtractorHealth)
	}
	if got := noExtractorInspections.Load(); got != 1 {
		t.Fatalf("no-extractor inspections = %d, want 1", got)
	}

	otherKey := bytes.Repeat([]byte{0x7f}, backupEncryptionKeySize)
	if bytes.Equal(otherKey, f.files.encryptionKey) {
		otherKey[0] ^= 0xff
	}
	otherFiles, err := NewEncryptedLocalBackupFiles(f.files.checkpointPath, otherKey)
	if err != nil {
		t.Fatalf("NewEncryptedLocalBackupFiles: %v", err)
	}
	rawWrongKey, err := otherFiles.NewCheckpointHealthSource(schemaCheckpointArtifacts{}, approved, extractors)
	if err != nil {
		t.Fatalf("wrong-key NewCheckpointHealthSource: %v", err)
	}
	wrongKeySource, wrongKeyInspections := wrapCheckpointInspectionCounter(t, rawWrongKey)
	wrongKeyHealth, err := wrongKeySource.BackupHealth(f.ctx, current)
	if err != nil {
		t.Fatalf("wrong-key BackupHealth: %v", err)
	}
	if wrongKeyHealth.Encryption != domain.BackupHealthUnhealthy {
		t.Fatalf("wrong-key Encryption = %q, want unhealthy", wrongKeyHealth.Encryption)
	}
	if got := wrongKeyInspections.Load(); got != 1 {
		t.Fatalf("wrong-key inspections = %d, want 1", got)
	}

	primaryAgain, err := f.source.BackupHealth(f.ctx, current)
	if err != nil || primaryAgain != allHealthyBackupHealth() {
		t.Fatalf("primary repeat BackupHealth = %+v, %v", primaryAgain, err)
	}
	if got := f.inspections.Load(); got != 1 {
		t.Fatalf("primary inspections after other sources = %d, want 1", got)
	}
}
