package store_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const newerDrainBuild domain.Digest = "sha256:3333333333333333333333333333333333333333333333333333333333333333"

type undoFixture struct {
	db, checkpoint, sha256 string
	localBackup            string
	checkpointEpoch        string
	drain                  domain.UpdateDrainTransition
}

type newerBuildWrites []string

func migrated(t *testing.T) newerBuildWrites {
	t.Helper()
	head, err := store.CurrentSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	return newerBuildWrites{
		`CREATE TABLE newer_build_table (id INTEGER PRIMARY KEY)`,
		`INSERT INTO schema_migrations (version, name, digest, applied_at) VALUES (` +
			strconv.Itoa(head+1) + `, '9999_newer.sql', 'sha256:00', '2026-11-13T00:00:00Z')`,
	}
}

func drainRowSQL(state domain.UpdateDrainState, build domain.Digest, at time.Time) string {
	return `INSERT INTO update_drain_transitions (state, build, forced, occurred_at) VALUES ('` +
		string(state) + `', '` + string(build) + `', 0, '` + at.Format(time.RFC3339Nano) + `')`
}

func newUndoFixture(t *testing.T, writes newerBuildWrites) undoFixture {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	base := filepath.Join(dir, "base.db")
	storetest.Copy(t, base)
	s, err := store.Open(ctx, base, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	drain := domain.UpdateDrainTransition{State: domain.UpdateDrainDraining, Build: drainBuild, OccurredAt: admissionEpoch}
	recordDrain(t, s, drain)
	state, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "update-checkpoint")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpoint := filepath.Join(stateDir, "freeside.db")
	if err := store.CopyDatabaseFile(ctx, base, checkpoint); err != nil {
		t.Fatal(err)
	}

	raw, err := sql.Open("sqlite", base)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	for _, statement := range append([]string{`PRAGMA journal_mode=WAL`, `PRAGMA wal_autocheckpoint=0`}, writes...) {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	live := filepath.Join(dir, "freeside.db")
	copyFile(t, base, live)
	if _, err := os.Stat(base + "-wal"); err == nil {
		copyFile(t, base+"-wal", live+"-wal")
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	localBackupDir := live + ".checkpoints"
	if err := os.Mkdir(localBackupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	localBackup := filepath.Join(localBackupDir, "latest.backup")
	if err := os.WriteFile(localBackup, []byte("the failed build's checkpoint"), 0o600); err != nil {
		t.Fatal(err)
	}
	return undoFixture{
		db: live, checkpoint: checkpoint, sha256: fileSHA256(t, checkpoint),
		localBackup: localBackup, checkpointEpoch: state.SyncEpoch, drain: drain,
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o600); err != nil { //nolint:gosec // G703: a path in the test's own temporary directory
		t.Fatal(err)
	}
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (f undoFixture) fileDigests(t *testing.T) map[string]string {
	t.Helper()
	digests := map[string]string{}
	for _, path := range []string{
		f.db, f.db + "-wal", f.checkpoint, f.localBackup,
		f.db + ".update-failed", f.db + ".update-failed-wal", f.db + ".update-restore",
	} {
		if _, err := os.Stat(path); err == nil {
			digests[path] = fileSHA256(t, path)
		}
	}
	return digests
}

func requireUnchanged(t *testing.T, f undoFixture, before map[string]string) {
	t.Helper()
	after := f.fileDigests(t)
	if len(after) != len(before) {
		t.Fatalf("files after a refusal = %v, want %v", after, before)
	}
	for path, digest := range before {
		if after[path] != digest {
			t.Fatalf("%s changed on a refusal", path)
		}
	}
}

func requireAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: err = %v, want it absent", path, err)
		}
	}
}

func requireRestored(t *testing.T, f undoFixture, result store.UpdateUndoResult) {
	t.Helper()
	ctx := t.Context()
	head, err := store.CurrentSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	if result.SchemaVersion != head {
		t.Fatalf("restored schema version = %d, want %d", result.SchemaVersion, head)
	}
	requireAbsent(t, f.checkpoint, f.db+"-wal", f.db+"-journal",
		f.db+".update-failed", f.db+".update-failed-wal", f.db+".update-failed-shm",
		f.db+".update-failed-journal", f.db+".update-restore", f.localBackup)
	info, err := os.Stat(f.db)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("restored database mode = %v, want 0600", mode)
	}
	s, err := store.OpenExisting(ctx, f.db, store.Options{})
	if err != nil {
		t.Fatalf("OpenExisting on the restored database: %v", err)
	}
	defer func() { _ = s.Close() }()
	state, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.SyncEpoch == f.checkpointEpoch || state.SyncEpoch == "" {
		t.Fatalf("restored sync_epoch = %q, want a new one (checkpoint's was %q)", state.SyncEpoch, f.checkpointEpoch)
	}
	if drain := drainInForce(t, s); drain == nil || *drain != f.drain {
		t.Fatalf("restored drain = %+v, want the checkpoint's %+v", drain, f.drain)
	}
}

func TestUndoUpdateRestoresMigratedDatabase(t *testing.T) {
	t.Parallel()
	f := newUndoFixture(t, migrated(t))
	if _, err := os.Stat(f.db + "-wal"); err != nil {
		t.Fatalf("fixture has no -wal: %v", err)
	}
	if _, err := store.OpenExisting(t.Context(), f.db, store.Options{}); err == nil {
		t.Fatal("the migrated live database opened at this binary's schema; the fixture did not migrate it")
	}
	result, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("UndoUpdate: %v", err)
	}
	if result.Resumed {
		t.Fatal("a fresh undo reported Resumed")
	}
	requireRestored(t, f, result)

	if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); !errors.Is(err, store.ErrNoPendingUpdateUndo) {
		t.Fatalf("second UndoUpdate: err = %v, want ErrNoPendingUpdateUndo", err)
	}
}

func TestUndoUpdateRefuses(t *testing.T) {
	t.Parallel()
	later := admissionEpoch.Add(time.Minute)
	cases := []struct {
		name    string
		writes  func(*testing.T) newerBuildWrites
		sha256  func(undoFixture) string
		lifted  bool
		message string
	}{
		{
			name: "drain lifted",
			writes: func(t *testing.T) newerBuildWrites {
				return append(migrated(t), drainRowSQL(domain.UpdateDrainLifted, newerDrainBuild, later))
			},
			lifted:  true,
			message: "lifted",
		},
		{
			name: "later draining row",
			writes: func(*testing.T) newerBuildWrites {
				return newerBuildWrites{
					`INSERT INTO update_drain_transitions (state, build, forced, occurred_at) VALUES ('draining', '` +
						string(drainBuild) + `', 1, '` + later.Format(time.RFC3339Nano) + `')`,
				}
			},
			message: "cannot be ruled out",
		},
		{
			name: "live log unreadable",
			writes: func(*testing.T) newerBuildWrites {
				return newerBuildWrites{`DROP TABLE update_drain_transitions`}
			},
			message: "update_drain_transitions",
		},
		{
			name: "live log lost the checkpoint's row",
			writes: func(*testing.T) newerBuildWrites {
				return newerBuildWrites{`DELETE FROM update_drain_transitions`}
			},
			message: "does not descend",
		},
		{
			name:    "checkpoint sha256 mismatch",
			writes:  migrated,
			sha256:  func(undoFixture) string { return strings.Repeat("0", 64) },
			message: "not the recorded",
		},
		{
			name:    "malformed sha256",
			writes:  migrated,
			sha256:  func(undoFixture) string { return "abc" },
			message: "64 hex digits",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUndoFixture(t, tc.writes(t))
			want := f.sha256
			if tc.sha256 != nil {
				want = tc.sha256(f)
			}
			before := f.fileDigests(t)
			_, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, want)
			if err == nil {
				t.Fatal("UndoUpdate succeeded")
			}
			if errors.Is(err, store.ErrUpdateDrainLifted) != tc.lifted {
				t.Fatalf("err = %v, want ErrUpdateDrainLifted %v", err, tc.lifted)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.message)
			}
			requireUnchanged(t, f, before)
		})
	}
}

func TestCheckUpdateUndo(t *testing.T) {
	t.Parallel()
	entry := func(id int64, state domain.UpdateDrainState, minute int) store.UpdateDrainLogEntry {
		return store.UpdateDrainLogEntry{ID: id, Transition: domain.UpdateDrainTransition{
			State: state, Build: drainBuild, OccurredAt: admissionEpoch.Add(time.Duration(minute) * time.Minute),
		}}
	}
	draining, lifted := domain.UpdateDrainDraining, domain.UpdateDrainLifted
	history := []store.UpdateDrainLogEntry{entry(1, draining, 0), entry(2, lifted, 1), entry(3, draining, 2)}
	cases := []struct {
		name             string
		checkpoint, live []store.UpdateDrainLogEntry
		allowed, isLift  bool
	}{
		{name: "same log", checkpoint: history, live: history, allowed: true},
		{name: "lifted after", checkpoint: history, live: append(history[:3:3], entry(4, lifted, 3)), isLift: true},
		{name: "drained again after", checkpoint: history, live: append(history[:3:3], entry(4, draining, 3))},
		{name: "empty checkpoint log", checkpoint: nil, live: history},
		{name: "checkpoint not drained", checkpoint: history[:2], live: history[:2]},
		{name: "live lacks the row", checkpoint: history, live: history[:2]},
		{name: "live row differs", checkpoint: history, live: append(history[:2:2], entry(3, draining, 9))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := store.CheckUpdateUndo(tc.checkpoint, tc.live)
			if (err == nil) != tc.allowed {
				t.Fatalf("CheckUpdateUndo: err = %v, want allowed %v", err, tc.allowed)
			}
			if errors.Is(err, store.ErrUpdateDrainLifted) != tc.isLift {
				t.Fatalf("CheckUpdateUndo: err = %v, want ErrUpdateDrainLifted %v", err, tc.isLift)
			}
		})
	}
}

func TestUndoUpdateResumes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		interrupt func(*testing.T, undoFixture)
	}{
		{
			name: "after setting the database aside",
			interrupt: func(t *testing.T, f undoFixture) {
				renameFile(t, f.db, f.db+".update-failed")
			},
		},
		{
			name: "after setting the -wal aside",
			interrupt: func(t *testing.T, f undoFixture) {
				renameFile(t, f.db, f.db+".update-failed")
				renameFile(t, f.db+"-wal", f.db+".update-failed-wal")
			},
		},
		{
			name: "after the swap, before finalizing",
			interrupt: func(t *testing.T, f undoFixture) {
				renameFile(t, f.db, f.db+".update-failed")
				renameFile(t, f.db+"-wal", f.db+".update-failed-wal")
				if err := store.CopyDatabaseFile(t.Context(), f.checkpoint, f.db); err != nil {
					t.Fatal(err)
				}
				execSQL(t, f.db, `UPDATE server_state SET sync_epoch = 'restored' WHERE id = 1`)
			},
		},
		{
			name: "after removing the set-aside database",
			interrupt: func(t *testing.T, f undoFixture) {
				if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err != nil {
					t.Fatal(err)
				}
				if err := store.CopyDatabaseFile(t.Context(), f.db, f.checkpoint); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUndoFixture(t, migrated(t))
			tc.interrupt(t, f)
			f.sha256 = fileSHA256(t, f.checkpoint)
			result, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
			if err != nil {
				t.Fatalf("resumed UndoUpdate: %v", err)
			}
			requireRestored(t, f, result)
		})
	}
}

func TestUndoUpdateRefusesForeignSetAside(t *testing.T) {
	t.Parallel()
	t.Run("live database not restored", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, migrated(t))
		copyFile(t, f.checkpoint, f.db+".update-failed")
		before := f.fileDigests(t)
		if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
			!strings.Contains(err.Error(), "not this undo's") {
			t.Fatalf("UndoUpdate: err = %v, want a refusal of the foreign set-aside file", err)
		}
		requireUnchanged(t, f, before)
	})
	t.Run("live database a daemon created mid-swap", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, migrated(t))
		renameFile(t, f.db, f.db+".update-failed")
		renameFile(t, f.db+"-wal", f.db+".update-failed-wal")
		created, err := store.Open(t.Context(), f.db, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := created.Close(); err != nil {
			t.Fatal(err)
		}
		before := f.fileDigests(t)
		if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
			!strings.Contains(err.Error(), "not this undo's") {
			t.Fatalf("UndoUpdate: err = %v, want a refusal that keeps the set-aside database", err)
		}
		if info, err := os.Stat(f.db + "-wal"); err == nil && info.Size() == 0 {
			if err := os.Remove(f.db + "-wal"); err != nil {
				t.Fatal(err)
			}
		}
		requireUnchanged(t, f, before)
	})
	t.Run("restored database reopened", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, migrated(t))
		renameFile(t, f.db, f.db+".update-failed")
		renameFile(t, f.db+"-wal", f.db+".update-failed-wal")
		copyFile(t, f.checkpoint, f.db)
		execSQL(t, f.db, `UPDATE server_state SET sync_epoch = 'reopened' WHERE id = 1`)
		execSQL(t, f.db, drainRowSQL(domain.UpdateDrainLifted, f.drain.Build, admissionEpoch.Add(time.Hour)))
		before := f.fileDigests(t)
		if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
			!strings.Contains(err.Error(), "not this undo's") {
			t.Fatalf("UndoUpdate: err = %v, want a refusal that keeps the set-aside database", err)
		}
		requireUnchanged(t, f, before)
	})
	t.Run("no checkpoint", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, migrated(t))
		copyFile(t, f.checkpoint, f.db+".update-failed")
		if err := os.Remove(f.checkpoint); err != nil {
			t.Fatal(err)
		}
		before := f.fileDigests(t)
		if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
			errors.Is(err, store.ErrNoPendingUpdateUndo) {
			t.Fatalf("UndoUpdate: err = %v, want a refusal that is not ErrNoPendingUpdateUndo", err)
		}
		requireUnchanged(t, f, before)
	})
}

func TestUpdateUndoPending(t *testing.T) {
	t.Parallel()
	t.Run("absent", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "freeside.db")
		pending, err := store.UpdateUndoPending(dbPath)
		if err != nil || pending {
			t.Fatalf("UpdateUndoPending = (%v, %v), want (false, nil)", pending, err)
		}
	})
	for _, tc := range []struct {
		name   string
		create func(t *testing.T, dbPath string)
	}{
		{
			name: "set-aside file",
			create: func(t *testing.T, dbPath string) {
				if err := os.WriteFile(dbPath+".update-failed", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "staged file",
			create: func(t *testing.T, dbPath string) {
				if err := os.WriteFile(dbPath+".update-restore", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "dangling symlink uses lstat",
			create: func(t *testing.T, dbPath string) {
				if err := os.Symlink(filepath.Join(filepath.Dir(dbPath), "missing"), dbPath+".update-failed"); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			tc.create(t, dbPath)
			pending, err := store.UpdateUndoPending(dbPath)
			if err != nil || !pending {
				t.Fatalf("UpdateUndoPending = (%v, %v), want (true, nil)", pending, err)
			}
		})
	}
	t.Run("stat error other than absence", func(t *testing.T) {
		t.Parallel()
		notADir := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateUndoPending(filepath.Join(notADir, "freeside.db")); err == nil {
			t.Fatal("UpdateUndoPending succeeded when parent path is a file")
		}
	})
}

func renameFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func execSQL(t *testing.T, path, statement string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

func TestUndoUpdateMovesALeftoverJournalAside(t *testing.T) {
	t.Parallel()
	f := newUndoFixture(t, migrated(t))
	if err := os.WriteFile(f.db+"-journal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("UndoUpdate: %v", err)
	}
	requireRestored(t, f, result)
}

func TestUndoUpdateRefusesADrainRowThatDoesNotValidate(t *testing.T) {
	t.Parallel()
	f := newUndoFixture(t, newerBuildWrites{
		drainRowSQL(domain.UpdateDrainState("state-from-a-newer-build"), newerDrainBuild,
			admissionEpoch.Add(time.Minute)),
	})
	before := f.fileDigests(t)
	_, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
	if err == nil || !strings.Contains(err.Error(), "update drain row") {
		t.Fatalf("UndoUpdate: err = %v, want the invalid drain row refused", err)
	}
	requireUnchanged(t, f, before)
}

func TestUndoUpdateReplacesALeftoverStagedCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		interrupt func(*testing.T, undoFixture)
	}{
		{name: "before the first rename", interrupt: func(*testing.T, undoFixture) {}},
		{
			name: "after setting the database aside",
			interrupt: func(t *testing.T, f undoFixture) {
				renameFile(t, f.db, f.db+".update-failed")
				renameFile(t, f.db+"-wal", f.db+".update-failed-wal")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUndoFixture(t, migrated(t))
			tc.interrupt(t, f)
			if err := os.WriteFile(f.db+".update-restore", []byte("a torn staged copy"), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
			if err != nil {
				t.Fatalf("UndoUpdate over a leftover staged copy: %v", err)
			}
			requireRestored(t, f, result)
		})
	}
}

func TestUndoUpdateRefusesARestoredCopyAtANewerSchema(t *testing.T) {
	t.Parallel()
	f := newUndoFixture(t, migrated(t))
	renameFile(t, f.db, f.db+".update-failed")
	renameFile(t, f.db+"-wal", f.db+".update-failed-wal")
	copyFile(t, f.checkpoint, f.db)
	execSQL(t, f.db, `UPDATE server_state SET sync_epoch = 'reopened' WHERE id = 1`)
	for _, statement := range migrated(t) {
		execSQL(t, f.db, statement)
	}
	before := f.fileDigests(t)
	if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
		!strings.Contains(err.Error(), "not this undo's") {
		t.Fatalf("UndoUpdate: err = %v, want a refusal that keeps the set-aside database", err)
	}
	requireUnchanged(t, f, before)
}

func TestUndoUpdateRemovesTheCheckpointLastSoAFailedRemovalResumes(t *testing.T) {
	t.Parallel()
	f := newUndoFixture(t, migrated(t))
	localBackupDir := filepath.Dir(f.localBackup)
	if err := os.Chmod(localBackupDir, 0o500); err != nil { //nolint:gosec // a test-owned directory made unwritable so its backup cannot be removed
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(localBackupDir, 0o700); err != nil { //nolint:gosec // a test-owned directory needs its write bit back for cleanup
			t.Error(err)
		}
	})
	if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil {
		t.Fatal("UndoUpdate removed a backup in an unwritable directory")
	}
	if _, err := os.Stat(f.checkpoint); err != nil {
		t.Fatalf("checkpoint after a failed removal: %v, want it kept for the rerun", err)
	}
	if err := os.Chmod(localBackupDir, 0o700); err != nil { //nolint:gosec // a test-owned directory gets its write bit back for the rerun
		t.Fatal(err)
	}
	result, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("rerun UndoUpdate: %v", err)
	}
	requireRestored(t, f, result)
}
