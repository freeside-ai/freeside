package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const undoDrainBuild domain.Digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

type undoUpdateFixture struct {
	db, checkpoint, sha256 string
}

func newUndoUpdateFixture(t *testing.T, liveWrites ...string) undoUpdateFixture {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	db := filepath.Join(dir, "freeside.db")
	st, err := store.Open(ctx, db, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State: domain.UpdateDrainDraining, Build: undoDrainBuild,
			OccurredAt: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	checkpoint := filepath.Join(dir, "checkpoint.db")
	if err := store.CopyDatabaseFile(ctx, db, checkpoint); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range liveWrites {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(checkpoint) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return undoUpdateFixture{db: db, checkpoint: checkpoint, sha256: hex.EncodeToString(sum[:])}
}

func (f undoUpdateFixture) args() []string {
	return []string{"-db", f.db, "-checkpoint", f.checkpoint, "-sha256", f.sha256}
}

func TestUndoUpdateCommandRestores(t *testing.T) {
	t.Parallel()
	f := newUndoUpdateFixture(t, `CREATE TABLE newer_build_table (id INTEGER PRIMARY KEY)`)
	var out bytes.Buffer
	if err := runUndoUpdateCommand(t.Context(), f.args(), &out, io.Discard); err != nil {
		t.Fatalf("undo-update: %v", err)
	}
	if !strings.Contains(out.String(), "restored "+f.db+" from the checkpoint taken ") {
		t.Fatalf("output = %q", out.String())
	}
	if _, err := os.Lstat(f.checkpoint); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkpoint after the undo: %v, want it deleted", err)
	}
	err := runUndoUpdateCommand(t.Context(), f.args(), io.Discard, io.Discard)
	if !errors.Is(err, store.ErrNoPendingUpdateUndo) || undoUpdateExitCode(err) != undoUpdateExitRefused {
		t.Fatalf("second undo-update: err = %v, want no pending undo with exit 1", err)
	}
}

func TestUndoUpdateCommandExitCodes(t *testing.T) {
	t.Parallel()
	lifted := `INSERT INTO update_drain_transitions (state, build, forced, occurred_at) VALUES ('lifted', '` +
		string(undoDrainBuild) + `', 0, '2026-11-13T09:01:00Z')`
	cases := []struct {
		name  string
		args  func(undoUpdateFixture) []string
		live  []string
		code  int
		lock  bool
		match string
	}{
		{name: "lifted", live: []string{lifted}, code: undoUpdateExitLifted, match: "nothing was restored"},
		{name: "daemon running", lock: true, code: undoUpdateExitRefused, match: "stop the daemon first"},
		{
			name: "sha256 mismatch",
			args: func(f undoUpdateFixture) []string {
				return []string{"-db", f.db, "-checkpoint", f.checkpoint, "-sha256", strings.Repeat("0", 64)}
			},
			code: undoUpdateExitRefused, match: "not the recorded",
		},
		{
			name:  "missing flag",
			args:  func(f undoUpdateFixture) []string { return []string{"-db", f.db, "-checkpoint", f.checkpoint} },
			code:  undoUpdateExitUsage,
			match: "required",
		},
		{
			name:  "positional argument",
			args:  func(f undoUpdateFixture) []string { return append(f.args(), "extra") },
			code:  undoUpdateExitUsage,
			match: "nothing else",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUndoUpdateFixture(t, tc.live...)
			if tc.lock {
				lock, err := daemonlock.Acquire(f.db)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = lock.Close() })
			}
			args := f.args()
			if tc.args != nil {
				args = tc.args(f)
			}
			before, err := os.ReadFile(f.db)
			if err != nil {
				t.Fatal(err)
			}
			err = runUndoUpdateCommand(t.Context(), args, io.Discard, io.Discard)
			if err == nil {
				t.Fatal("undo-update succeeded")
			}
			if got := undoUpdateExitCode(err); got != tc.code {
				t.Fatalf("exit code = %d, want %d (err %v)", got, tc.code, err)
			}
			if !strings.Contains(err.Error(), tc.match) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.match)
			}
			after, err := os.ReadFile(f.db)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("the live database changed on a refusal")
			}
			if _, err := os.Stat(f.checkpoint); err != nil {
				t.Fatalf("checkpoint after a refusal: %v, want it kept", err)
			}
		})
	}
}

func TestStoppedDaemonAccessRefusedDuringPendingUpdateRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newUndoUpdateFixture(t)
	checkpointDir := filepath.Join(filepath.Dir(f.db), store.UpdateCheckpointDirName)
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpointDB := filepath.Join(checkpointDir, "freeside.db")
	if err := store.CopyDatabaseFile(ctx, f.checkpoint, checkpointDB); err != nil {
		t.Fatal(err)
	}
	cpRoot, err := os.OpenRoot(checkpointDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cpRoot.Close() }()
	checkpointBody, err := cpRoot.ReadFile("freeside.db")
	if err != nil {
		t.Fatal(err)
	}
	checkpointSum := sha256.Sum256(checkpointBody)
	checkpointSHA := hex.EncodeToString(checkpointSum[:])
	if err := cpRoot.WriteFile("swapped", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := openStoreOrControl(f.db); err == nil || !strings.Contains(err.Error(), "update recovery is pending") {
		t.Fatalf("openStoreOrControl during pending recovery = %v, want refusal", err)
	}
	if _, _, err := openCommandStore(ctx, f.db, store.Options{}, storeExisting); err == nil ||
		!strings.Contains(err.Error(), "update recovery is pending") {
		t.Fatalf("openCommandStore during pending recovery = %v, want refusal", err)
	}
	if _, err := requireNoDaemon("auth add", f.db); err == nil || !strings.Contains(err.Error(), "update recovery is pending") {
		t.Fatalf("requireNoDaemon during pending recovery = %v, want refusal", err)
	}

	var out bytes.Buffer
	if err := runUndoUpdateCommand(ctx, []string{"-db", f.db, "-checkpoint", checkpointDB, "-sha256", checkpointSHA}, &out, io.Discard); err != nil {
		t.Fatalf("undo-update during pending recovery: %v", err)
	}

	access, err := openStoreOrControl(f.db)
	if err != nil {
		t.Fatalf("openStoreOrControl after undo cleared checkpoint db: %v", err)
	}
	if err := access.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRunWithDriverlessRetryBlocksFallbackForProvisionalExecutionUpdate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	oldBuild := domain.Digest("sha256:" + strings.Repeat("a", 64))
	newBuild := domain.Digest("sha256:" + strings.Repeat("b", 64))
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		now := time.Now().UTC()
		if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: domain.InstanceSectionExecution,
			Value:   []byte(`{"enabled":true}`),
			SetBy:   "test",
		}, now); err != nil {
			return err
		}
		if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: "project-widgets",
			Section:   domain.ProjectSectionRepository,
			Value:     []byte(`{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`),
			SetBy:     "test",
		}, now); err != nil {
			return err
		}
		if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: "project-widgets",
			Section:   domain.ProjectSectionAllowedPaths,
			Value:     []byte(`["src/"]`),
			SetBy:     "test",
		}, now); err != nil {
			return err
		}
		if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: "project-widgets",
			Section:   domain.ProjectSectionApprovedRecipe,
			Value:     []byte(`"sha256:` + strings.Repeat("c", 64) + `"`),
			SetBy:     "test",
		}, now); err != nil {
			return err
		}
		if _, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: "project-widgets",
			Section:   domain.ProjectSectionEnabled,
			Value:     []byte(`{"enabled":true}`),
			SetBy:     "test",
		}, now); err != nil {
			return err
		}
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State: domain.UpdateDrainDraining, Build: oldBuild, OccurredAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	checkpointDir := filepath.Join(root, store.UpdateCheckpointDirName)
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpointDB := filepath.Join(checkpointDir, "freeside.db")
	if err := store.CopyDatabaseFile(ctx, dbPath, checkpointDB); err != nil {
		t.Fatal(err)
	}
	cpRoot, err := os.OpenRoot(checkpointDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cpRoot.Close() }()
	body, err := cpRoot.ReadFile("freeside.db")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	env := "CHECKPOINT_VERSION=2\n" +
		"CHECKPOINT_SHA256=" + hex.EncodeToString(sum[:]) + "\n" +
		"NEW_DAEMON_DIGEST=" + strings.Repeat("b", 64) + "\n" +
		"NEW_DAEMON_BUILD=" + string(newBuild) + "\n" +
		"REQUIRE_EXECUTION=true\n" +
		"CHECKPOINT_TAKEN_AT=2026-12-24T00:00:00Z\n" +
		"LOG_SIZE=0\n" +
		"PREVIOUS_APP_INODE=1\n" +
		"DATABASE_PATH=" + dbPath + "\n"
	if err := cpRoot.WriteFile("update.env", []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cpRoot.WriteFile("swapped", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(root, "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	authLock, err := publish.AcquireAuthorityWriterLock(authDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = authLock.Close() }()

	cfg := config{
		Environment:   environmentEphemeral,
		DBPath:        dbPath,
		StateDir:      root,
		ListenAddr:    "127.0.0.1:0",
		AuthorityLock: authLock,
		StoredExecution: &daemoncompose.StoredExecution{
			Launch: daemoncompose.RunLaunch{StateDir: root},
		},
	}
	cfg.seams.Build = newBuild
	h, _, stop, err := runWithDriverlessRetry(func() (context.Context, func()) {
		return context.WithCancel(ctx)
	}, cfg)
	if stop != nil {
		stop()
	}
	if h != nil {
		_ = h.Close()
		t.Fatal("runWithDriverlessRetry returned a driverless daemon for a checkpointed execution-required update")
	}
	if err == nil || !daemoncompose.BlocksDriverlessFallback(err) {
		t.Fatalf("runWithDriverlessRetry err = %v, want ProvisionalUpdateError blocking driverless fallback", err)
	}
	log, err := store.ReadUpdateDrainLog(ctx, dbPath)
	if err != nil {
		t.Fatalf("ReadUpdateDrainLog: %v", err)
	}
	if len(log) != 1 || log[0].Transition.State != domain.UpdateDrainDraining {
		t.Fatalf("drain log after blocked driverless fallback = %+v, want drain still in force", log)
	}
}
