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
	"slices"
	"strings"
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
	PreservedLive  bool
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
	checkpointDir := filepath.Dir(checkpointPath)
	finalEnvPath := filepath.Join(checkpointDir, updateCheckpointFinalEnvFile)
	finalDBPath := filepath.Join(checkpointDir, updateCheckpointFinalDBFile)
	finalDBTmp := filepath.Join(checkpointDir, updateCheckpointFinalDBTmpFile)
	finalEnvTmp := filepath.Join(checkpointDir, updateCheckpointFinalEnvTmpFile)
	updateEnvPath := filepath.Join(checkpointDir, updateCheckpointEnvFile)

	sourcePath := checkpointPath
	isV2 := false
	var v2Meta UpdateCheckpointMetadata
	if envExists, err := pathExists(updateEnvPath); err != nil {
		return UpdateUndoResult{}, err
	} else if envExists {
		meta, legacy, err := parseUpdateEnv(updateEnvPath)
		if err != nil {
			return UpdateUndoResult{}, fmt.Errorf("update checkpoint metadata: %w", err)
		}
		if !legacy {
			if meta.CheckpointSHA256 != strings.ToLower(checkpointSHA256) {
				return UpdateUndoResult{}, fmt.Errorf("update.env sha256 %s does not match requested %s",
					meta.CheckpointSHA256, checkpointSHA256)
			}
			if err := checkCheckpointDatabasePath(meta.DatabasePath, dbPath); err != nil {
				return UpdateUndoResult{}, err
			}
			isV2 = true
			v2Meta = meta
		}
	}

	result := UpdateUndoResult{CheckpointTime: checkpointInfo.ModTime().UTC(), Resumed: failedExists}
	liveExists, err := pathExists(dbPath)
	if err != nil {
		return UpdateUndoResult{}, err
	}

	if isV2 {
		finalEnvExists, err := pathExists(finalEnvPath)
		if err != nil {
			return UpdateUndoResult{}, err
		}
		checkpointLog, err := ReadUpdateDrainLog(ctx, checkpointPath)
		if err != nil {
			return UpdateUndoResult{}, err
		}
		checkpointSchema, err := ReadSchemaVersion(ctx, checkpointPath)
		if err != nil {
			return UpdateUndoResult{}, fmt.Errorf("read the checkpoint schema version: %w", err)
		}
		if finalEnvExists {
			if _, err := verifySealedFinalCopy(ctx, finalEnvPath, finalDBPath, v2Meta, checkpointLog, checkpointSchema); err != nil {
				return UpdateUndoResult{}, fmt.Errorf("sealed pre-migration checkpoint: %w", err)
			}
			sourcePath = finalDBPath
		} else {
			if failedExists {
				return UpdateUndoResult{}, fmt.Errorf("%s exists without a sealed pre-migration copy, so it is not this undo's; inspect it", failedPath)
			}
			if !liveExists {
				return UpdateUndoResult{}, fmt.Errorf("live database %s does not exist", dbPath)
			}
			liveLog, err := ReadUpdateDrainLog(ctx, dbPath)
			if err != nil {
				return UpdateUndoResult{}, err
			}
			if err := CheckUpdateUndo(checkpointLog, liveLog); err != nil {
				return UpdateUndoResult{}, err
			}
			liveSchema, err := ReadSchemaVersion(ctx, dbPath)
			if err != nil {
				return UpdateUndoResult{}, fmt.Errorf("read the live schema version: %w", err)
			}
			if liveSchema != checkpointSchema {
				return UpdateUndoResult{}, fmt.Errorf("live database schema version %d differs from checkpoint schema version %d without a sealed pre-migration copy; cannot safely restore without losing late writes",
					liveSchema, checkpointSchema)
			}
			started, err := hasNewDaemonStartForBuild(ctx, checkpointPath, dbPath, v2Meta.NewDaemonBuild)
			if err != nil {
				return UpdateUndoResult{}, err
			}
			if started {
				return UpdateUndoResult{}, fmt.Errorf("build %s modified %s without a sealed pre-migration copy; cannot safely restore",
					v2Meta.NewDaemonBuild, dbPath)
			}
			epoch, err := randomEpoch()
			if err != nil {
				return UpdateUndoResult{}, err
			}
			if err := setSyncEpoch(ctx, dbPath, epoch); err != nil {
				return UpdateUndoResult{}, fmt.Errorf("refresh the preserved database's sync epoch: %w", err)
			}
			_, localBackupPath, _, err := defaultLocalBackupPaths(dbPath)
			if err != nil {
				return UpdateUndoResult{}, err
			}
			cleanup := append(sideFiles(stagedPath), localBackupPath, stagedPath, finalDBTmp, finalEnvTmp, finalDBPath, checkpointPath)
			if err := removeFiles(cleanup...); err != nil {
				return UpdateUndoResult{}, err
			}
			if err := syncDir(filepath.Dir(dbPath)); err != nil {
				return UpdateUndoResult{}, err
			}
			if checkpointDir != filepath.Dir(dbPath) {
				if err := syncDir(checkpointDir); err != nil {
					return UpdateUndoResult{}, err
				}
			}
			result.SchemaVersion = liveSchema
			result.PreservedLive = true
			return result, nil
		}
	}

	sourceHolds, sourceCols, err := readMintHoldsSchemaAgnostic(ctx, sourcePath)
	if err != nil {
		return UpdateUndoResult{}, err
	}
	sourceSchema, err := ReadSchemaVersion(ctx, sourcePath)
	if err != nil {
		return UpdateUndoResult{}, fmt.Errorf("read the checkpoint schema version: %w", err)
	}
	sourceLog, err := ReadUpdateDrainLog(ctx, sourcePath)
	if err != nil {
		return UpdateUndoResult{}, err
	}

	switch {
	case !failedExists:
		if !liveExists {
			return UpdateUndoResult{}, fmt.Errorf("live database %s does not exist", dbPath)
		}
		if err := checkUndoLogs(ctx, sourcePath, dbPath); err != nil {
			return UpdateUndoResult{}, err
		}
		failedHolds, failedCols, err := readMintHoldsSchemaAgnostic(ctx, dbPath)
		if err != nil {
			return UpdateUndoResult{}, err
		}
		if err := checkMintHoldSchemaRepresentable(sourceCols, failedCols, failedHolds); err != nil {
			return UpdateUndoResult{}, err
		}
		cleanupStaged := append(sideFiles(failedPath), stagedPath)
		cleanupStaged = append(cleanupStaged, sideFiles(stagedPath)...)
		if err := removeFiles(cleanupStaged...); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := stageUpdateRestore(ctx, sourcePath, stagedPath, sourceSchema, sourceLog, sourceHolds, failedHolds); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := swapInUpdateRestore(dbPath, failedPath, stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
	case !liveExists:
		if err := finishMovingSideFiles(dbPath, failedPath); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := checkUndoLogs(ctx, sourcePath, failedPath); err != nil {
			return UpdateUndoResult{}, err
		}
		failedHolds, failedCols, err := readMintHoldsSchemaAgnostic(ctx, failedPath)
		if err != nil {
			return UpdateUndoResult{}, err
		}
		if err := checkMintHoldSchemaRepresentable(sourceCols, failedCols, failedHolds); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := removeFiles(append([]string{stagedPath}, sideFiles(stagedPath)...)...); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := stageUpdateRestore(ctx, sourcePath, stagedPath, sourceSchema, sourceLog, sourceHolds, failedHolds); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := swapInUpdateRestore(dbPath, failedPath, stagedPath); err != nil {
			return UpdateUndoResult{}, err
		}
	default:
		swapped, err := restoredFromCheckpoint(ctx, sourcePath, dbPath)
		if err != nil {
			return UpdateUndoResult{}, err
		}
		if !swapped {
			return UpdateUndoResult{}, fmt.Errorf("%s exists but %s was not restored from the checkpoint, so it is not this undo's; inspect it",
				failedPath, dbPath)
		}
		failedHolds, failedCols, err := readMintHoldsSchemaAgnostic(ctx, failedPath)
		if err != nil {
			return UpdateUndoResult{}, fmt.Errorf("verify preserved mint holds from %s: %w", failedPath, err)
		}
		if err := checkMintHoldSchemaRepresentable(sourceCols, failedCols, failedHolds); err != nil {
			return UpdateUndoResult{}, err
		}
		if err := verifyMintHoldsPreserved(ctx, dbPath, sourceHolds, failedHolds); err != nil {
			return UpdateUndoResult{}, fmt.Errorf("verify restored database mint holds: %w", err)
		}
	}

	result.SchemaVersion, err = ReadSchemaVersion(ctx, dbPath)
	if err != nil {
		return UpdateUndoResult{}, fmt.Errorf("read the restored schema version: %w", err)
	}
	if result.SchemaVersion != sourceSchema {
		return UpdateUndoResult{}, fmt.Errorf("restored database schema version %d differs from checkpoint schema version %d",
			result.SchemaVersion, sourceSchema)
	}
	_, localBackupPath, _, err := defaultLocalBackupPaths(dbPath)
	if err != nil {
		return UpdateUndoResult{}, err
	}
	cleanup := append(sideFiles(failedPath), sideFiles(stagedPath)...)
	cleanup = append(cleanup, localBackupPath, failedPath, stagedPath, finalDBTmp, finalEnvTmp)
	if isV2 {
		cleanup = append(cleanup, finalEnvPath, finalDBPath)
	}
	cleanup = append(cleanup, checkpointPath)
	if err := removeFiles(cleanup...); err != nil {
		return UpdateUndoResult{}, err
	}
	if err := syncDir(filepath.Dir(dbPath)); err != nil {
		return UpdateUndoResult{}, err
	}
	if checkpointDir != filepath.Dir(dbPath) {
		if err := syncDir(checkpointDir); err != nil {
			return UpdateUndoResult{}, err
		}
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

func removeStagedRestore(stagedPath string) error {
	return removeFiles(append([]string{stagedPath}, sideFiles(stagedPath)...)...)
}

func stageUpdateRestore(
	ctx context.Context,
	sourcePath, stagedPath string,
	sourceSchema int,
	sourceLog []UpdateDrainLogEntry,
	sourceHolds, failedHolds []InstallationMintHold,
) error {
	if err := removeStagedRestore(stagedPath); err != nil {
		return fmt.Errorf("clear stale staged checkpoint: %w", err)
	}
	if err := CopyDatabaseFile(ctx, sourcePath, stagedPath); err != nil {
		return errors.Join(fmt.Errorf("stage the checkpoint: %w", err), removeStagedRestore(stagedPath))
	}
	if err := mergeMintHolds(ctx, stagedPath, failedHolds); err != nil {
		return errors.Join(fmt.Errorf("stage the checkpoint: %w", err), removeStagedRestore(stagedPath))
	}
	epoch, err := randomEpoch()
	if err != nil {
		return errors.Join(err, removeStagedRestore(stagedPath))
	}
	if err := setSyncEpoch(ctx, stagedPath, epoch); err != nil {
		return errors.Join(fmt.Errorf("stage the checkpoint: %w", err), removeStagedRestore(stagedPath))
	}
	if err := verifyStagedRestore(ctx, stagedPath, sourceSchema, sourceLog, epoch, sourceHolds, failedHolds); err != nil {
		return errors.Join(fmt.Errorf("verify the staged checkpoint: %w", err), removeStagedRestore(stagedPath))
	}
	if err := syncFile(stagedPath); err != nil {
		return errors.Join(fmt.Errorf("stage the checkpoint: %w", err), removeStagedRestore(stagedPath))
	}
	return nil
}

func verifyStagedRestore(
	ctx context.Context,
	stagedPath string,
	sourceSchema int,
	sourceLog []UpdateDrainLogEntry,
	wantEpoch string,
	sourceHolds, failedHolds []InstallationMintHold,
) error {
	stagedSchema, err := ReadSchemaVersion(ctx, stagedPath)
	if err != nil {
		return err
	}
	if stagedSchema != sourceSchema {
		return fmt.Errorf("staged schema version %d differs from checkpoint schema version %d", stagedSchema, sourceSchema)
	}
	gotEpoch, err := readSyncEpoch(ctx, stagedPath)
	if err != nil {
		return err
	}
	if gotEpoch != wantEpoch {
		return fmt.Errorf("staged sync_epoch %q does not match expected %q", gotEpoch, wantEpoch)
	}
	stagedLog, err := ReadUpdateDrainLog(ctx, stagedPath)
	if err != nil {
		return err
	}
	if !sameDrainLog(sourceLog, stagedLog) {
		return errors.New("staged update drain log differs from checkpoint")
	}
	return verifyMintHoldsPreserved(ctx, stagedPath, sourceHolds, failedHolds)
}

var requiredMintHoldColumns = []string{"installation_id", "registration_id", "requested_at", "held_until"}

func readMintHoldsSchemaAgnostic(ctx context.Context, path string) ([]InstallationMintHold, []string, error) {
	db, err := openSchemaAgnostic(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read installation mint holds of %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()
	cols, err := tableColumnNames(ctx, db, "publish_installation_mint_holds")
	if err != nil {
		return nil, nil, fmt.Errorf("read installation mint holds schema of %s: %w", path, err)
	}
	for _, req := range requiredMintHoldColumns {
		if !slices.Contains(cols, req) {
			return nil, nil, fmt.Errorf("read installation mint holds of %s: table lacks required column %q", path, req)
		}
	}
	rows, err := db.QueryContext(ctx,
		`SELECT installation_id, registration_id, requested_at, held_until FROM publish_installation_mint_holds ORDER BY installation_id`)
	if err != nil {
		return nil, nil, fmt.Errorf("read installation mint holds of %s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	var holds []InstallationMintHold
	for rows.Next() {
		var (
			hold                   InstallationMintHold
			requestedAt, heldUntil string
		)
		if err := rows.Scan(&hold.InstallationID, &hold.RegistrationID, &requestedAt, &heldUntil); err != nil {
			return nil, nil, fmt.Errorf("read installation mint holds of %s: %w", path, err)
		}
		if hold.RequestedAt, err = parseTime(requestedAt); err != nil {
			return nil, nil, fmt.Errorf("installation mint hold %d of %s: requested_at: %w", hold.InstallationID, path, err)
		}
		if hold.HeldUntil, err = parseTime(heldUntil); err != nil {
			return nil, nil, fmt.Errorf("installation mint hold %d of %s: held_until: %w", hold.InstallationID, path, err)
		}
		if err := hold.validate(); err != nil {
			return nil, nil, fmt.Errorf("installation mint hold %d of %s: %w", hold.InstallationID, path, err)
		}
		holds = append(holds, hold)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read installation mint holds of %s: %w", path, err)
	}
	return holds, cols, nil
}

func tableColumnNames(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info('%s')`, table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var (
			cid        int
			name, kind string
			notNull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &kind, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func checkMintHoldSchemaRepresentable(sourceCols, failedCols []string, failedHolds []InstallationMintHold) error {
	if len(failedHolds) == 0 {
		return nil
	}
	for _, col := range failedCols {
		if !slices.Contains(sourceCols, col) || !slices.Contains(requiredMintHoldColumns, col) {
			return fmt.Errorf("restored schema cannot preserve publish_installation_mint_holds column %q for %d unresolved mint holds",
				col, len(failedHolds))
		}
	}
	return nil
}

func mergeMintHolds(ctx context.Context, stagedPath string, failedHolds []InstallationMintHold) error {
	if len(failedHolds) == 0 {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: stagedPath}).EscapedPath()+
		"?mode=rw&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return fmt.Errorf("open %s for mint holds: %w", stagedPath, err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin mint hold carry transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, hold := range failedHolds {
		var existingHeldUntilRaw string
		err := tx.QueryRowContext(ctx,
			`SELECT held_until FROM publish_installation_mint_holds WHERE installation_id = ?`,
			hold.InstallationID).Scan(&existingHeldUntilRaw)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx, recordInstallationMintHoldSQL,
				hold.InstallationID, hold.RegistrationID,
				formatTime(hold.RequestedAt), formatTime(hold.HeldUntil)); err != nil {
				return fmt.Errorf("carry mint hold %d: %w", hold.InstallationID, err)
			}
		case err != nil:
			return fmt.Errorf("read staged mint hold %d: %w", hold.InstallationID, err)
		default:
			existingHeldUntil, err := parseTime(existingHeldUntilRaw)
			if err != nil {
				return fmt.Errorf("parse staged mint hold %d held_until: %w", hold.InstallationID, err)
			}
			if hold.HeldUntil.After(existingHeldUntil) {
				if _, err := tx.ExecContext(ctx, recordInstallationMintHoldSQL,
					hold.InstallationID, hold.RegistrationID,
					formatTime(hold.RequestedAt), formatTime(hold.HeldUntil)); err != nil {
					return fmt.Errorf("extend mint hold %d: %w", hold.InstallationID, err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit carried mint holds: %w", err)
	}
	return db.Close()
}

func verifyMintHoldsPreserved(
	ctx context.Context, path string, sourceHolds, failedHolds []InstallationMintHold,
) error {
	if len(sourceHolds) == 0 && len(failedHolds) == 0 {
		return nil
	}
	got, _, err := readMintHoldsSchemaAgnostic(ctx, path)
	if err != nil {
		return err
	}
	byID := make(map[int64]InstallationMintHold, len(got))
	for _, hold := range got {
		byID[hold.InstallationID] = hold
	}
	for _, want := range append(slices.Clone(sourceHolds), failedHolds...) {
		have, ok := byID[want.InstallationID]
		if !ok {
			return fmt.Errorf("installation %d mint hold was not preserved", want.InstallationID)
		}
		if have.HeldUntil.Before(want.HeldUntil) {
			return fmt.Errorf("installation %d mint hold was shortened from %s to %s",
				want.InstallationID, formatTime(want.HeldUntil), formatTime(have.HeldUntil))
		}
	}
	return nil
}

func finishMovingSideFiles(dbPath, failedPath string) error {
	live, failed := sideFiles(dbPath), sideFiles(failedPath)
	moved := false
	for i := range live {
		liveExists, err := pathExists(live[i])
		if err != nil {
			return err
		}
		if !liveExists {
			continue
		}
		failedExists, err := pathExists(failed[i])
		if err != nil {
			return err
		}
		if failedExists {
			return fmt.Errorf("both %s and %s exist; cannot establish which side file belongs to the failed database",
				live[i], failed[i])
		}
		if err := os.Rename(live[i], failed[i]); err != nil {
			return fmt.Errorf("finish moving %s aside: %w", sideFileSuffixes[i], err)
		}
		moved = true
	}
	if moved {
		return syncDir(filepath.Dir(dbPath))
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
	if !sameDrainLog(checkpointLog, liveLog) {
		return false, nil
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

func sameDrainLog(a, b []UpdateDrainLogEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || !sameDrainTransition(a[i].Transition, b[i].Transition) {
			return false
		}
	}
	return true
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
