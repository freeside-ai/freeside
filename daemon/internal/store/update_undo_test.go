package store_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	aside := filepath.Join(t.TempDir(), "latest.backup")
	if err := os.Rename(f.localBackup, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.localBackup, "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
	if err == nil || !strings.Contains(err.Error(), f.localBackup) {
		t.Fatalf("UndoUpdate with a non-empty directory at the backup = %v, want its removal refused by path", err)
	}
	if _, err := os.Stat(f.checkpoint); err != nil {
		t.Fatalf("checkpoint after a failed removal: %v, want it kept for the rerun", err)
	}
	if err := os.RemoveAll(f.localBackup); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, f.localBackup); err != nil {
		t.Fatal(err)
	}
	result, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("rerun UndoUpdate: %v", err)
	}
	requireRestored(t, f, result)
}

func writeV2UpdateCheckpoint(
	t *testing.T, f undoFixture, newBuild domain.Digest, requireExecution bool,
) string {
	t.Helper()
	dir := filepath.Dir(f.checkpoint)
	env := "CHECKPOINT_VERSION=2\n" +
		"CHECKPOINT_SHA256=" + f.sha256 + "\n" +
		"NEW_DAEMON_DIGEST=" + strings.TrimPrefix(string(newBuild), "sha256:") + "\n" +
		"NEW_DAEMON_BUILD=" + string(newBuild) + "\n" +
		"REQUIRE_EXECUTION=" + strconv.FormatBool(requireExecution) + "\n" +
		"CHECKPOINT_TAKEN_AT=2026-12-24T00:00:00Z\n" +
		"LOG_SIZE=0\n" +
		"PREVIOUS_APP_INODE=1\n" +
		"DATABASE_PATH=" + f.db + "\n"
	if err := os.WriteFile(filepath.Join(dir, "update.env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "swapped"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func mintStrikeSQL(installationID, registrationID int64, requestedAt, heldUntil time.Time) string {
	return `INSERT INTO publish_installation_mint_strikes (installation_id, registration_id, requested_at, held_until) VALUES (` +
		strconv.FormatInt(installationID, 10) + `, ` + strconv.FormatInt(registrationID, 10) + `, '` +
		requestedAt.UTC().Format(time.RFC3339Nano) + `', '` + heldUntil.UTC().Format(time.RFC3339Nano) + `')` +
		` ON CONFLICT(installation_id, requested_at) DO UPDATE SET registration_id=excluded.registration_id, held_until=excluded.held_until`
}

func requireUndoMintDeadlines(t *testing.T, dbPath string, installationID int64, want ...time.Time) {
	t.Helper()
	s, err := store.OpenExisting(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var got []time.Time
	for _, strike := range readMintStrikes(t, s, installationID) {
		got = append(got, strike.HeldUntil)
	}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("installation %d strike deadlines = %v, want %v", installationID, got, want)
	}
}

func appendLateExecutionSetting(t *testing.T, dbPath, setBy string) {
	t.Helper()
	ctx := t.Context()
	s, err := store.OpenExisting(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: domain.InstanceSectionExecution,
			Value:   []byte(`{"enabled":true}`),
			SetBy:   setBy,
		}, admissionEpoch.Add(5*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func hasInstanceSettingSetBy(t *testing.T, dbPath, setBy string) bool {
	t.Helper()
	ctx := t.Context()
	s, err := store.OpenExisting(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var found bool
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		revs, err := tx.InstanceSettingsRevisions(ctx)
		for _, rev := range revs {
			if rev.SetBy == setBy {
				found = true
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestPrepareProvisionalUpdateSealsLateWritesAndNeverRefreshes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newUndoFixture(t, nil)
	checkpointDir := writeV2UpdateCheckpoint(t, f, newerDrainBuild, true)

	appendLateExecutionSetting(t, f.db, "late-client")

	first, err := store.PrepareProvisionalUpdate(ctx, f.db, newerDrainBuild, admissionEpoch)
	if err != nil {
		t.Fatalf("first PrepareProvisionalUpdate: %v", err)
	}
	if first == nil || !first.RequireExecution {
		t.Fatalf("first provisional = %+v, want RequireExecution=true", first)
	}
	finalBefore := fileSHA256(t, filepath.Join(checkpointDir, "final.db"))

	for _, stmt := range migrated(t) {
		execSQL(t, f.db, stmt)
	}
	execSQL(t, f.db, `DELETE FROM instance_settings_revisions`)

	second, err := store.PrepareProvisionalUpdate(ctx, f.db, newerDrainBuild, admissionEpoch.Add(time.Minute))
	if err != nil {
		t.Fatalf("second PrepareProvisionalUpdate: %v", err)
	}
	if second == nil || second.FinalSHA256 != first.FinalSHA256 {
		t.Fatalf("second provisional = %+v, want unchanged FinalSHA256 %s", second, first.FinalSHA256)
	}
	if got := fileSHA256(t, filepath.Join(checkpointDir, "final.db")); got != finalBefore {
		t.Fatalf("final.db changed on candidate retry: %s != %s", got, finalBefore)
	}

	result, err := store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("UndoUpdate: %v", err)
	}
	requireRestored(t, f, result)
	requireAbsent(t, filepath.Join(checkpointDir, "final.db"), filepath.Join(checkpointDir, "final.env"))

	if !hasInstanceSettingSetBy(t, f.db, "late-client") {
		t.Fatal("late acknowledged write was lost after restore")
	}
}

func TestUndoUpdateV2PreservesUntouchedLiveDatabaseBeforeSealing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newUndoFixture(t, nil)
	writeV2UpdateCheckpoint(t, f, newerDrainBuild, true)

	appendLateExecutionSetting(t, f.db, "late-before-seal")

	result, err := store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("UndoUpdate before sealing: %v", err)
	}
	if !result.PreservedLive {
		t.Fatal("UndoUpdate before sealing did not report PreservedLive")
	}
	requireRestored(t, f, result)

	if !hasInstanceSettingSetBy(t, f.db, "late-before-seal") {
		t.Fatal("late write after PreservedLive undo was lost")
	}
}

func TestUndoUpdateV2RefusesUnsealedCandidateMutation(t *testing.T) {
	t.Parallel()
	t.Run("migrated without final.env", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, migrated(t))
		writeV2UpdateCheckpoint(t, f, newerDrainBuild, true)
		if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
			!strings.Contains(err.Error(), "without a sealed pre-migration copy") {
			t.Fatalf("UndoUpdate = %v, want refusal for unsealed migration", err)
		}
	})
	t.Run("daemon_starts recorded without final.env", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, newerBuildWrites{
			`INSERT INTO daemon_starts (process_started_at, build) VALUES ('2026-12-24T00:01:00Z', '` + string(newerDrainBuild) + `')`,
		})
		writeV2UpdateCheckpoint(t, f, newerDrainBuild, true)
		if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
			!strings.Contains(err.Error(), "without a sealed pre-migration copy") {
			t.Fatalf("UndoUpdate = %v, want refusal for unsealed candidate start", err)
		}
	})
}

func TestUndoUpdatePreservesUnresolvedMintStrikesAcrossRollbackAndRepeatFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t0 := admissionEpoch
	t1 := t0.Add(time.Hour)
	t2 := t0.Add(2 * time.Hour)
	t3 := t0.Add(3 * time.Hour)
	later := t0.Add(time.Minute)

	f := newUndoFixture(t, append(migrated(t),
		mintStrikeSQL(701, 11, t0, t2),
		mintStrikeSQL(701, 11, later, t2),
		mintStrikeSQL(702, 12, t0, t3),
	))
	execSQL(t, f.checkpoint, mintStrikeSQL(701, 11, t0, t3))
	execSQL(t, f.checkpoint, mintStrikeSQL(703, 13, t0, t1))
	f.sha256 = fileSHA256(t, f.checkpoint)

	result, err := store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("first UndoUpdate: %v", err)
	}
	requireRestored(t, f, result)
	requireUndoMintDeadlines(t, f.db, 701, t3, t2)
	requireUndoMintDeadlines(t, f.db, 702, t3)
	requireUndoMintDeadlines(t, f.db, 703, t1)

	if err := store.CopyDatabaseFile(ctx, f.db, f.checkpoint); err != nil {
		t.Fatal(err)
	}
	f.sha256 = fileSHA256(t, f.checkpoint)
	execSQL(t, f.db, mintStrikeSQL(702, 12, t0, t1))
	execSQL(t, f.db, mintStrikeSQL(702, 12, later, t1))
	for _, stmt := range migrated(t) {
		execSQL(t, f.db, stmt)
	}

	result, err = store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("second UndoUpdate: %v", err)
	}
	requireRestored(t, f, result)
	requireUndoMintDeadlines(t, f.db, 701, t3, t2)
	requireUndoMintDeadlines(t, f.db, 702, t3, t1)
}

func readPriorMintHolds(t *testing.T, path string) map[int64]string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(),
		`SELECT installation_id, requested_at || ' ' || held_until FROM publish_installation_mint_holds`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	holds := map[int64]string{}
	for rows.Next() {
		var (
			installationID int64
			window         string
		)
		if err := rows.Scan(&installationID, &window); err != nil {
			t.Fatal(err)
		}
		holds[installationID] = window
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return holds
}

func TestUndoUpdateFoldsMintStrikesIntoTheOneRowTableWithoutShorteningAny(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	requested := admissionEpoch
	held := requested.Add(69 * time.Minute)
	window := func(shift time.Duration) string {
		return requested.Add(shift).Format(time.RFC3339Nano) + " " + held.Add(shift).Format(time.RFC3339Nano)
	}

	dir := t.TempDir()
	checkpoint := filepath.Join(dir, "update-checkpoint.db")
	store.CopySnapshotThrough(t, checkpoint, "0181_")
	execSQL(t, checkpoint, drainRowSQL(domain.UpdateDrainDraining, drainBuild, admissionEpoch))
	for _, installationID := range []string{"801", "802", "803"} {
		execSQL(t, checkpoint, `INSERT INTO publish_installation_mint_holds
			(installation_id, registration_id, requested_at, held_until) VALUES (`+installationID+`, 11, '`+
			requested.Format(time.RFC3339Nano)+`', '`+held.Format(time.RFC3339Nano)+`')`)
	}
	oldSchema, err := store.ReadSchemaVersion(ctx, checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "freeside.db")
	checkpointLive := func() string {
		t.Helper()
		if err := store.CopyDatabaseFile(ctx, live, checkpoint); err != nil {
			t.Fatal(err)
		}
		return fileSHA256(t, checkpoint)
	}
	candidate := func(strikes ...store.InstallationMintStrike) {
		t.Helper()
		s, err := store.Open(ctx, live, store.Options{})
		if err != nil {
			t.Fatalf("migrate the candidate's database: %v", err)
		}
		for _, strike := range strikes {
			if err := recordMintStrike(t, s, strike); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	undo := func(checkpointSHA256 string, want map[int64]string) {
		t.Helper()
		result, err := store.UndoUpdate(ctx, live, checkpoint, checkpointSHA256)
		if err != nil {
			t.Fatalf("UndoUpdate: %v", err)
		}
		if result.SchemaVersion != oldSchema {
			t.Fatalf("restored schema version = %d, want the old build's %d", result.SchemaVersion, oldSchema)
		}
		if got := readPriorMintHolds(t, live); !maps.Equal(got, want) {
			t.Fatalf("holds after undo = %v, want %v", got, want)
		}
	}
	strike := func(installationID int64, shift time.Duration) store.InstallationMintStrike {
		s := mintStrikeAt(requested.Add(shift))
		s.InstallationID, s.RegistrationID = installationID, 11
		return s
	}

	if err := store.CopyDatabaseFile(ctx, checkpoint, live); err != nil {
		t.Fatal(err)
	}
	candidate(strike(802, 2*time.Minute), strike(802, time.Minute), strike(804, time.Minute))
	undo(fileSHA256(t, checkpoint), map[int64]string{
		801: window(0), 802: window(2 * time.Minute), 803: window(0), 804: window(time.Minute),
	})

	repeatSHA256 := checkpointLive()
	candidate(strike(801, 5*time.Minute))
	undo(repeatSHA256, map[int64]string{
		801: window(5 * time.Minute), 802: window(2 * time.Minute), 803: window(0), 804: window(time.Minute),
	})
}

func TestUndoUpdateResumesAndPreservesWALMintStrike(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	t0 := admissionEpoch
	t2 := t0.Add(2 * time.Hour)

	f := newUndoFixture(t, append(migrated(t), mintStrikeSQL(808, 22, t0, t2)))
	renameFile(t, f.db, f.db+".update-failed")

	result, err := store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("resumed UndoUpdate after rename without WAL move: %v", err)
	}
	if !result.Resumed {
		t.Fatal("expected Resumed=true")
	}
	requireRestored(t, f, result)
	requireUndoMintDeadlines(t, f.db, 808, t2)
}

func TestUndoUpdateRefusesUnrepresentableMintStrikeSchema(t *testing.T) {
	t.Parallel()
	t0 := admissionEpoch
	for name, tc := range map[string]struct {
		writes newerBuildWrites
		want   string
	}{
		"added column": {
			newerBuildWrites{
				`ALTER TABLE publish_installation_mint_strikes ADD COLUMN reason INTEGER NOT NULL DEFAULT 1`,
				mintStrikeSQL(909, 33, t0, t0.Add(time.Hour)),
			},
			"cannot preserve publish_installation_mint_strikes column",
		},
		"neither table": {
			newerBuildWrites{`DROP TABLE publish_installation_mint_strikes`},
			"neither publish_installation_mint_strikes nor publish_installation_mint_holds exists",
		},
		"both tables": {
			newerBuildWrites{`CREATE TABLE publish_installation_mint_holds (installation_id INTEGER PRIMARY KEY)`},
			"both publish_installation_mint_strikes and publish_installation_mint_holds exist",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newUndoFixture(t, append(migrated(t), tc.writes...))
			before := f.fileDigests(t)
			if _, err := store.UndoUpdate(t.Context(), f.db, f.checkpoint, f.sha256); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("UndoUpdate = %v, want %q", err, tc.want)
			}
			requireUnchanged(t, f, before)
		})
	}
}

func TestUpdateRecoveryPendingTracksSwappedCheckpoint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "freeside.db")
	checkpointDir := filepath.Join(dir, "update-checkpoint")
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.UpdateRecoveryPending(dbPath); err != nil || pending {
		t.Fatalf("before swapped: (%v, %v), want (false, nil)", pending, err)
	}
	if err := os.WriteFile(filepath.Join(checkpointDir, "swapped"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.UpdateRecoveryPending(dbPath); err != nil || pending {
		t.Fatalf("swapped without checkpoint db: (%v, %v), want (false, nil)", pending, err)
	}
	if err := os.WriteFile(filepath.Join(checkpointDir, "freeside.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.UpdateRecoveryPending(dbPath); err != nil || !pending {
		t.Fatalf("swapped with checkpoint db: (%v, %v), want (true, nil)", pending, err)
	}
	if err := os.Remove(filepath.Join(checkpointDir, "freeside.db")); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.UpdateRecoveryPending(dbPath); err != nil || pending {
		t.Fatalf("after checkpoint db removed: (%v, %v), want (false, nil)", pending, err)
	}
}

func TestPrepareProvisionalUpdateRejectsEmptyAndCorruptUpdateEnv(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	newBuild := domain.Digest("sha256:" + strings.Repeat("c", 64))
	for _, tc := range []struct {
		name string
		env  string
	}{
		{name: "empty", env: ""},
		{name: "log-only", env: "LOG_SIZE=0\n"},
		{name: "v2-empty-db-path", env: "CHECKPOINT_VERSION=2\nCHECKPOINT_SHA256=" + strings.Repeat("a", 64) +
			"\nNEW_DAEMON_DIGEST=" + strings.Repeat("c", 64) +
			"\nNEW_DAEMON_BUILD=" + string(newBuild) +
			"\nREQUIRE_EXECUTION=true\nDATABASE_PATH=\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUndoFixture(t, nil)
			checkpointDir := filepath.Dir(f.checkpoint)
			cpRoot, err := os.OpenRoot(checkpointDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cpRoot.Close() }()
			if err := cpRoot.WriteFile("update.env", []byte(tc.env), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := cpRoot.WriteFile("swapped", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.PrepareProvisionalUpdate(ctx, f.db, newBuild, admissionEpoch); err == nil {
				t.Fatalf("PrepareProvisionalUpdate(%s) succeeded, want fail-closed error", tc.name)
			}
		})
	}
}

func TestUndoUpdateClearsStaleStagedJournalSideFile(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newUndoFixture(t, migrated(t))
	dbRoot, err := os.OpenRoot(filepath.Dir(f.db))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dbRoot.Close() }()
	if err := dbRoot.WriteFile(filepath.Base(f.db)+".update-restore-journal", []byte("stale hot journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
	if err != nil {
		t.Fatalf("UndoUpdate with stale staged journal: %v", err)
	}
	requireRestored(t, f, result)
	if _, err := os.Stat(f.db + ".update-restore-journal"); !os.IsNotExist(err) {
		t.Fatalf("stale staged journal still present: %v", err)
	}
}

func TestPrepareProvisionalUpdateAndUndoAllowHistoricalBuildStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	newBuild := domain.Digest("sha256:" + strings.Repeat("d", 64))

	t.Run("unsealed undo tolerates historical start", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, nil)
		st, err := store.OpenExisting(ctx, f.db, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			_, _, err := tx.RecordDaemonStart(ctx, admissionEpoch.Add(-2*time.Hour), newBuild)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.checkpoint); err != nil {
			t.Fatal(err)
		}
		if err := store.CopyDatabaseFile(ctx, f.db, f.checkpoint); err != nil {
			t.Fatal(err)
		}
		f.sha256 = fileSHA256(t, f.checkpoint)
		writeV2UpdateCheckpoint(t, f, newBuild, true)

		result, err := store.UndoUpdate(ctx, f.db, f.checkpoint, f.sha256)
		if err != nil {
			t.Fatalf("UndoUpdate with historical build start: %v", err)
		}
		if !result.PreservedLive {
			t.Fatal("expected PreservedLive=true when only historical start exists")
		}
	})

	t.Run("prepare seals despite historical start and still rejects new unsealed start", func(t *testing.T) {
		t.Parallel()
		f := newUndoFixture(t, nil)
		st, err := store.OpenExisting(ctx, f.db, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			_, _, err := tx.RecordDaemonStart(ctx, admissionEpoch.Add(-2*time.Hour), newBuild)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.checkpoint); err != nil {
			t.Fatal(err)
		}
		if err := store.CopyDatabaseFile(ctx, f.db, f.checkpoint); err != nil {
			t.Fatal(err)
		}
		f.sha256 = fileSHA256(t, f.checkpoint)
		writeV2UpdateCheckpoint(t, f, newBuild, true)

		provisional, err := store.PrepareProvisionalUpdate(ctx, f.db, newBuild, admissionEpoch)
		if err != nil || provisional == nil {
			t.Fatalf("PrepareProvisionalUpdate with historical build start = (%+v, %v), want sealed provisional update", provisional, err)
		}

		checkpointDir := filepath.Dir(f.checkpoint)
		if err := os.Remove(filepath.Join(checkpointDir, "final.env")); err != nil {
			t.Fatal(err)
		}
		st, err = store.OpenExisting(ctx, f.db, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			_, _, err := tx.RecordDaemonStart(ctx, admissionEpoch.Add(time.Minute), newBuild)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := store.PrepareProvisionalUpdate(ctx, f.db, newBuild, admissionEpoch); err == nil {
			t.Fatal("PrepareProvisionalUpdate succeeded after new post-checkpoint start without final.env")
		}
	})
}
