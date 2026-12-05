package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestCheckpointRestoreRotatesEpochAndRollsBackData drives the real §5.14 /
// §5.10 restore: checkpoint a state, advance past it, then restore. The
// checkpoint's data (and revision) come back, post-checkpoint rows are gone,
// and the sync_epoch is fresh in the same operation. The item->conversation
// foreign key exercises the deferred-FK copy (alphabetical order inserts
// attention_items before conversations).
func TestCheckpointRestoreRotatesEpochAndRollsBackData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})

	convID := domain.ConversationID("conv-1")
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, domain.Conversation{ID: convID, Status: domain.ConversationIdle}); err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, newItem(t, "item-1", &convID, 1))
	}); err != nil {
		t.Fatalf("seed checkpoint state: %v", err)
	}

	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState before checkpoint: %v", err)
	}
	beforeVersion := itemVersion(t, s, "item-1")

	checkpoint := filepath.Join(t.TempDir(), "checkpoint.db")
	if err := s.Checkpoint(ctx, checkpoint); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	// Advance past the checkpoint: bump item-1 (entity_version climbs) and add
	// item-2, each a client-visible write that moves the revision.
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, newItem(t, "item-1", &convID, 2))
	}); err != nil {
		t.Fatalf("advance item-1: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, newItem(t, "item-2", &convID, 1))
	}); err != nil {
		t.Fatalf("add item-2: %v", err)
	}
	advanced, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState after advance: %v", err)
	}
	if advanced.Revision <= before.Revision {
		t.Fatalf("advance did not move revision %d -> %d", before.Revision, advanced.Revision)
	}

	restored, err := s.Restore(ctx, checkpoint)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	// Epoch rotated to a fresh value, atomically with the data copy.
	if restored.SyncEpoch == "" || restored.SyncEpoch == before.SyncEpoch {
		t.Fatalf("restore epoch = %q (before %q), want a fresh non-empty epoch", restored.SyncEpoch, before.SyncEpoch)
	}
	// Revision rolled back to the checkpoint under the new epoch.
	if restored.Revision != before.Revision {
		t.Fatalf("restore revision = %d, want checkpoint revision %d", restored.Revision, before.Revision)
	}
	// The heartbeat surface reports the same restored state.
	current, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState after restore: %v", err)
	}
	if current != restored {
		t.Fatalf("ServerState after restore = %+v, want %+v", current, restored)
	}
	// item-1 regressed to its checkpoint version; item-2 (post-checkpoint) is gone.
	if got := itemVersion(t, s, "item-1"); got != beforeVersion {
		t.Fatalf("item-1 entity_version after restore = %d, want checkpoint version %d", got, beforeVersion)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, getErr := tx.GetAttentionItem(ctx, "item-2")
		if getErr == nil {
			t.Fatal("item-2 survived restore, want it dropped as post-checkpoint state")
		}
		return nil
	}); err != nil {
		t.Fatalf("Read item-2: %v", err)
	}
}

// TestRestoreLeavesTheConnectionClean guards the connection-state cleanup: a
// restore toggles foreign_keys and attaches the checkpoint on the store's
// single pooled connection, and must leave neither leaked. After a restore,
// foreign_keys is back on (a leak would silently disable the store's
// fail-closed FK posture) and a second checkpoint/restore succeeds (a leaked
// attachment would fail the next ATTACH).
func TestRestoreLeavesTheConnectionClean(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, newItem(t, "item-1", nil, 1))
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	first := filepath.Join(t.TempDir(), "first.db")
	if err := s.Checkpoint(ctx, first); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if _, err := s.Restore(ctx, first); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	pragmas, err := s.Pragmas(ctx)
	if err != nil {
		t.Fatalf("Pragmas: %v", err)
	}
	if !pragmas.ForeignKeys {
		t.Fatal("restore left foreign_keys disabled on the pooled connection")
	}

	// A second checkpoint/restore proves the first restore detached its
	// checkpoint: a leaked attachment would fail this ATTACH.
	second := filepath.Join(t.TempDir(), "second.db")
	if err := s.Checkpoint(ctx, second); err != nil {
		t.Fatalf("second Checkpoint: %v", err)
	}
	if _, err := s.Restore(ctx, second); err != nil {
		t.Fatalf("second Restore: %v", err)
	}
}

// TestRestoreRoundTripsComprehensionRows guards migration 0065's append-only
// delete triggers against restore. A restore issues DELETE FROM against every
// table; the new decision_action_surfaces, comprehension_events, and
// comprehension_defects tables each carry a BEFORE DELETE trigger that aborts
// the delete, so once any of them holds a row a restore fails unless it
// suspends those guards. Seed one row in each new append-only table,
// checkpoint, then restore, and confirm the copy succeeds, the rows survive,
// and the guards are canonically reinstated (a second restore re-verifies them).
func TestRestoreRoundTripsComprehensionRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)
	seedComprehensionDeps(t, ctx, s, f)
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	contract, actionSurface, cardOpened, actionTaken := comprehensionFixtures(t, f, ts)
	defect := domain.ComprehensionDefect{
		ItemID: f.item.ID, ClaimDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		RecordedAt: ts.Add(3 * time.Hour), Reason: "the readiness summary overstated the passing checks",
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutDeviceCapabilityContract(ctx, contract, ts); err != nil {
			return err
		}
		_, err := tx.PutDecisionActionSurface(ctx, actionSurface, ts)
		return err
	}); err != nil {
		t.Fatalf("write contract/surface: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, err := tx.RecordComprehensionEvent(ctx, cardOpened); err != nil {
			return err
		}
		if _, err := tx.RecordComprehensionEvent(ctx, actionTaken); err != nil {
			return err
		}
		return tx.RecordComprehensionDefect(ctx, defect)
	}); err != nil {
		t.Fatalf("record events/defect: %v", err)
	}

	checkpoint := filepath.Join(t.TempDir(), "checkpoint.db")
	if err := s.Checkpoint(ctx, checkpoint); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	// Restore over a live database that already holds comprehension rows: the
	// DELETE FROM in the copy would abort on the append-only triggers if the
	// restore did not suspend them.
	if _, err := s.Restore(ctx, checkpoint); err != nil {
		t.Fatalf("Restore with comprehension rows present: %v", err)
	}

	var (
		surfaces []domain.DecisionActionSurface
		events   []domain.ComprehensionEvent
		defects  []domain.ComprehensionDefect
	)
	if err := s.ReadComprehension(ctx, func(tx *store.ComprehensionReadTx) error {
		var err error
		if surfaces, err = tx.ListDecisionActionSurfaces(ctx); err != nil {
			return err
		}
		if events, err = tx.ListComprehensionEvents(ctx); err != nil {
			return err
		}
		defects, err = tx.ListComprehensionDefects(ctx)
		return err
	}); err != nil {
		t.Fatalf("read comprehension after restore: %v", err)
	}
	if len(surfaces) != 1 || len(events) != 2 || len(defects) != 1 {
		t.Fatalf("after restore: surfaces=%d events=%d defects=%d, want 1/2/1",
			len(surfaces), len(events), len(defects))
	}

	// A second restore re-runs suspendDeleteGuards, which reads each trigger's
	// SQL and rejects a non-canonical definition. It passes only if the first
	// restore reinstated all four guards exactly.
	if _, err := s.Restore(ctx, checkpoint); err != nil {
		t.Fatalf("second Restore (guards not canonically reinstated?): %v", err)
	}
}

// TestCheckpointFileIsOwnerOnly: a checkpoint carries device credentials and
// pairing rows and is a portable artifact, so it must be owner-only on disk
// rather than rely on its parent directory's mode (VACUUM INTO otherwise
// honours the umask, e.g. 0644).
func TestCheckpointFileIsOwnerOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	path := filepath.Join(t.TempDir(), "checkpoint.db")
	if err := s.Checkpoint(ctx, path); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat checkpoint: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("checkpoint file mode = %04o, want 0600", perm)
	}
}

// itemVersion reads the persisted §5.14 entity_version for an item.
func itemVersion(t *testing.T, s *store.Store, id domain.ItemID) int64 {
	t.Helper()
	var version int64
	if err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		_, snap, err := tx.GetAttentionItemSnapshot(context.Background(), id)
		version = snap.EntityVersion
		return err
	}); err != nil {
		t.Fatalf("read %q version: %v", id, err)
	}
	return version
}

// newItem builds a minimal valid open attention item; itemVersion controls the
// domain ItemVersion so an advance is a real transition.
func newItem(t *testing.T, id domain.ItemID, conv *domain.ConversationID, itemVersion int) domain.AttentionItem {
	t.Helper()
	expires := time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectProject, ID: "proj-1"},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "checks are green and the diff is ready",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss},
		PRHeadSHA:         "cafebabe",
		PRReference:       &domain.PRReference{Repo: "owner/repo", Number: 123},
		ItemVersion:       itemVersion,
		InterruptionClass: domain.InterruptionPlannedGate,
		ExpiresWhen:       &expires, Status: domain.StatusOpen,
		ConversationID: conv,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem(%q): %v", id, err)
	}
	return item
}

func TestCheckpointRefusesToOverwriteAnExistingFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	path := filepath.Join(t.TempDir(), "checkpoint.db")
	existing := []byte("an earlier checkpoint")
	if err := os.WriteFile(path, existing, 0o600); err != nil {
		t.Fatalf("seed existing file: %v", err)
	}
	if err := s.Checkpoint(ctx, path); err == nil {
		t.Fatal("Checkpoint wrote over an existing file")
	}
	got, err := os.ReadFile(path) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatalf("read existing file: %v", err)
	}
	if !bytes.Equal(got, existing) {
		t.Fatal("Checkpoint changed an existing file it refused")
	}
}

func TestRestoreRefusesACheckpointFromAnotherSchemaVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	checkpoint := filepath.Join(t.TempDir(), "checkpoint.db")
	if err := s.Checkpoint(ctx, checkpoint); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	db, err := sql.Open("sqlite", checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := db.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, digest, applied_at)
		 SELECT MAX(version) + 1, 'from_a_newer_daemon', 'sha256:newer', '2026-12-05T00:00:00Z'
		 FROM schema_migrations`)
	if err := errors.Join(execErr, db.Close()); err != nil {
		t.Fatalf("advance the checkpoint's schema: %v", err)
	}
	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState before restore: %v", err)
	}
	if _, err := s.Restore(ctx, checkpoint); err == nil || !strings.Contains(err.Error(), "schema version") {
		t.Fatalf("Restore = %v, want the schema mismatch refused", err)
	}
	after, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState after refused restore: %v", err)
	}
	if after != before {
		t.Fatalf("ServerState after refused restore = %+v, want %+v unchanged", after, before)
	}
}
