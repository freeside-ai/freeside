package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrUpdateDrainLifted = errors.New("the update drain was lifted after the checkpoint")

var ErrNoPendingUpdateUndo = errors.New("no pending update undo")

var sideFileSuffixes = []string{"-wal", "-shm", "-journal"}

const (
	updateUndoFailedSuffix = ".update-failed"
	updateUndoStagedSuffix = ".update-restore"
)

func UpdateUndoPending(dbPath string) (bool, error) {
	for _, suffix := range []string{updateUndoFailedSuffix, updateUndoStagedSuffix} {
		exists, err := pathExists(dbPath + suffix)
		if err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

type UpdateDrainLogEntry struct {
	ID         int64
	Transition domain.UpdateDrainTransition
}

func ReadUpdateDrainLog(ctx context.Context, path string) ([]UpdateDrainLogEntry, error) {
	db, err := openSchemaAgnostic(path)
	if err != nil {
		return nil, fmt.Errorf("read the update drain log of %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx,
		`SELECT id, state, build, forced, occurred_at FROM update_drain_transitions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("read the update drain log of %s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	var log []UpdateDrainLogEntry
	for rows.Next() {
		var (
			entry              UpdateDrainLogEntry
			state, build, when string
		)
		if err := rows.Scan(&entry.ID, &state, &build, &entry.Transition.Forced, &when); err != nil {
			return nil, fmt.Errorf("read the update drain log of %s: %w", path, err)
		}
		at, err := parseTime(when)
		if err != nil {
			return nil, fmt.Errorf("update drain row %d of %s: occurred_at: %w", entry.ID, path, err)
		}
		entry.Transition.State = domain.UpdateDrainState(state)
		entry.Transition.Build = domain.Digest(build)
		entry.Transition.OccurredAt = at
		if err := entry.Transition.Validate(); err != nil {
			return nil, fmt.Errorf("update drain row %d of %s: %w", entry.ID, path, err)
		}
		log = append(log, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the update drain log of %s: %w", path, err)
	}
	return log, nil
}

func CheckUpdateUndo(checkpoint, live []UpdateDrainLogEntry) error {
	if len(checkpoint) == 0 {
		return errors.New("the checkpoint has no update drain row, so it was not taken under an update drain")
	}
	held := checkpoint[len(checkpoint)-1]
	if held.Transition.State != domain.UpdateDrainDraining {
		return fmt.Errorf("the checkpoint's latest update drain row %d is %s, not draining", held.ID, held.Transition.State)
	}
	at := -1
	for i, entry := range live {
		if entry.ID == held.ID {
			at = i
			break
		}
	}
	if at < 0 || !sameDrainTransition(live[at].Transition, held.Transition) {
		return fmt.Errorf("the live database does not hold the checkpoint's update drain row %d, so it does not descend from the checkpoint", held.ID)
	}
	later := live[at+1:]
	for _, entry := range later {
		if entry.Transition.State == domain.UpdateDrainLifted {
			return fmt.Errorf("%w: row %d lifted it at %s", ErrUpdateDrainLifted,
				entry.ID, entry.Transition.OccurredAt.Format(time.RFC3339))
		}
	}
	if len(later) > 0 {
		return fmt.Errorf("the live update drain log has %d rows after the checkpoint's, so a lift cannot be ruled out", len(later))
	}
	return nil
}

func sameDrainTransition(a, b domain.UpdateDrainTransition) bool {
	return a.State == b.State && a.Build == b.Build && a.Forced == b.Forced && a.OccurredAt.Equal(b.OccurredAt)
}

type UpdateUndoResult struct {
	CheckpointTime time.Time
	SchemaVersion  int
	Resumed        bool
}

func UndoUpdate(ctx context.Context, dbPath, checkpointPath, checkpointSHA256 string) (UpdateUndoResult, error) {
	failedPath := dbPath + updateUndoFailedSuffix
	stagedPath := dbPath + updateUndoStagedSuffix
	checkpointInfo, checkpointErr := os.Lstat(checkpointPath)
	failedExists, err := pathExists(failedPath)
	if err != nil {
		return UpdateUndoResult{}, err
	}
	switch {
	case errors.Is(checkpointErr, os.ErrNotExist) && !failedExists:
		return UpdateUndoResult{}, fmt.Errorf("%w: neither %s nor %s exists", ErrNoPendingUpdateUndo, checkpointPath, failedPath)
	case errors.Is(checkpointErr, os.ErrNotExist):
		return UpdateUndoResult{}, fmt.Errorf("%s exists but the checkpoint %s does not, so it is not this undo's; inspect it",
			failedPath, checkpointPath)
	case checkpointErr != nil:
		return UpdateUndoResult{}, fmt.Errorf("checkpoint: %w", checkpointErr)
	case !checkpointInfo.Mode().IsRegular():
		return UpdateUndoResult{}, fmt.Errorf("checkpoint %s is not a regular file", checkpointPath)
	}
	if err := checkFileSHA256(checkpointPath, checkpointSHA256); err != nil {
		return UpdateUndoResult{}, err
	}
	result := UpdateUndoResult{CheckpointTime: checkpointInfo.ModTime().UTC(), Resumed: failedExists}

	liveExists, err := pathExists(dbPath)
	if err != nil {
		return UpdateUndoResult{}, err
	}
	switch {
	case !failedExists:
		if !liveExists {
			return UpdateUndoResult{}, fmt.Errorf("live database %s does not exist", dbPath)
		}
		if err := checkUndoLogs(ctx, checkpointPath, dbPath); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := removeFiles(append(sideFiles(failedPath), stagedPath)...); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := stageUpdateRestore(ctx, checkpointPath, stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := swapInUpdateRestore(dbPath, failedPath, stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
	case !liveExists:
		if err := removeFiles(stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := stageUpdateRestore(ctx, checkpointPath, stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := swapInUpdateRestore(dbPath, failedPath, stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
	default:
		swapped, err := restoredFromCheckpoint(ctx, checkpointPath, dbPath)
		if err != nil {
			return UpdateUndoResult{}, err
		}
		if !swapped {
			return UpdateUndoResult{}, fmt.Errorf("%s exists but %s was not restored from the checkpoint, so it is not this undo's; inspect it",
				failedPath, dbPath)
		}
	}

	result.SchemaVersion, err = ReadSchemaVersion(ctx, dbPath)
	if err != nil {
		return UpdateUndoResult{}, fmt.Errorf("read the restored schema version: %w", err)
	}
	_, localBackupPath, _, err := defaultLocalBackupPaths(dbPath)
	if err != nil {
		return UpdateUndoResult{}, err
	}
	if err := removeFiles(append(sideFiles(failedPath), localBackupPath, failedPath, checkpointPath)...); err != nil {
		return UpdateUndoResult{}, err
	}
	if err := syncDir(filepath.Dir(dbPath)); err != nil {
		return UpdateUndoResult{}, err
	}
	return result, nil
}

func checkUndoLogs(ctx context.Context, checkpointPath, dbPath string) error {
	checkpointLog, err := ReadUpdateDrainLog(ctx, checkpointPath)
	if err != nil {
		return err
	}
	liveLog, err := ReadUpdateDrainLog(ctx, dbPath)
	if err != nil {
		return err
	}
	return CheckUpdateUndo(checkpointLog, liveLog)
}

func stageUpdateRestore(ctx context.Context, checkpointPath, stagedPath string) error {
	if err := CopyDatabaseFile(ctx, checkpointPath, stagedPath); err != nil {
		return fmt.Errorf("stage the checkpoint: %w", err)
	}
	epoch, err := randomEpoch()
	if err != nil {
		return errors.Join(err, os.Remove(stagedPath))
	}
	if err := setSyncEpoch(ctx, stagedPath, epoch); err != nil {
		return errors.Join(fmt.Errorf("stage the checkpoint: %w", err), os.Remove(stagedPath))
	}
	if err := syncFile(stagedPath); err != nil {
		return errors.Join(fmt.Errorf("stage the checkpoint: %w", err), os.Remove(stagedPath))
	}
	return nil
}

func setSyncEpoch(ctx context.Context, path, epoch string) error {
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+
		"?mode=rw&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	result, err := db.ExecContext(ctx, `UPDATE server_state SET sync_epoch = ? WHERE id = 1`, epoch)
	if err == nil {
		var n int64
		if n, err = result.RowsAffected(); err == nil && n != 1 {
			err = fmt.Errorf("server_state has %d rows with id 1, want 1", n)
		}
	}
	return errors.Join(err, db.Close())
}

func swapInUpdateRestore(dbPath, failedPath, stagedPath string) error {
	if exists, err := pathExists(dbPath); err != nil {
		return err
	} else if exists {
		if err := os.Rename(dbPath, failedPath); err != nil {
			return fmt.Errorf("set the live database aside: %w", err)
		}
	}
	live, failed := sideFiles(dbPath), sideFiles(failedPath)
	for i := range live {
		if err := os.Rename(live[i], failed[i]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("set the live database's %s aside: %w", sideFileSuffixes[i], err)
		}
	}
	dir := filepath.Dir(dbPath)
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := os.Rename(stagedPath, dbPath); err != nil {
		return fmt.Errorf("put the checkpoint in place: %w", err)
	}
	return syncDir(dir)
}

func restoredFromCheckpoint(ctx context.Context, checkpointPath, dbPath string) (bool, error) {
	checkpointEpoch, err := readSyncEpoch(ctx, checkpointPath)
	if err != nil {
		return false, err
	}
	liveEpoch, err := readSyncEpoch(ctx, dbPath)
	if err != nil {
		return false, err
	}
	if checkpointEpoch == liveEpoch {
		return false, nil
	}
	checkpointLog, err := ReadUpdateDrainLog(ctx, checkpointPath)
	if err != nil {
		return false, err
	}
	liveLog, err := ReadUpdateDrainLog(ctx, dbPath)
	if err != nil {
		return false, err
	}
	if len(checkpointLog) != len(liveLog) {
		return false, nil
	}
	for i := range checkpointLog {
		if checkpointLog[i].ID != liveLog[i].ID ||
			!sameDrainTransition(checkpointLog[i].Transition, liveLog[i].Transition) {
			return false, nil
		}
	}
	checkpointVersion, err := ReadSchemaVersion(ctx, checkpointPath)
	if err != nil {
		return false, err
	}
	liveVersion, err := ReadSchemaVersion(ctx, dbPath)
	if err != nil {
		return false, err
	}
	return checkpointVersion == liveVersion, nil
}

func readSyncEpoch(ctx context.Context, path string) (string, error) {
	db, err := openSchemaAgnostic(path)
	if err != nil {
		return "", fmt.Errorf("read the sync epoch of %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()
	var epoch string
	if err := db.QueryRowContext(ctx, `SELECT sync_epoch FROM server_state WHERE id = 1`).Scan(&epoch); err != nil {
		return "", fmt.Errorf("read the sync epoch of %s: %w", path, err)
	}
	return epoch, nil
}

func checkFileSHA256(path, want string) error {
	decoded, err := hex.DecodeString(want)
	if err != nil || len(decoded) != sha256.Size {
		return fmt.Errorf("checkpoint sha256 %q is not 64 hex digits", want)
	}
	file, err := os.Open(path) //nolint:gosec // G304: the operator-named checkpoint
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	if got := sum.Sum(nil); !bytes.Equal(got, decoded) {
		return fmt.Errorf("checkpoint %s has sha256 %s, not the recorded %s", path, hex.EncodeToString(got), want)
	}
	return nil
}

func sideFiles(path string) []string {
	files := make([]string, len(sideFileSuffixes))
	for i, suffix := range sideFileSuffixes {
		files[i] = path + suffix
	}
	return files
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

func removeFiles(paths ...string) error {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	return nil
}

func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // G304: a file this undo created
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func syncDir(dir string) error {
	file, err := os.Open(dir) //nolint:gosec // G304: the database's own directory
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return errors.Join(file.Sync(), file.Close())
}
