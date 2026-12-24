package store

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	UpdateCheckpointDirName         = "update-checkpoint"
	updateCheckpointSwappedFile     = "swapped"
	updateCheckpointEnvFile         = "update.env"
	updateCheckpointDBFile          = "freeside.db"
	updateCheckpointFinalEnvFile    = "final.env"
	updateCheckpointFinalDBFile     = "final.db"
	updateCheckpointFinalDBTmpFile  = "final.db.tmp"
	updateCheckpointFinalEnvTmpFile = "final.env.tmp"
	updateCheckpointVersionV2       = "2"
)

type UpdateCheckpointMetadata struct {
	Version          int
	CheckpointSHA256 string
	NewDaemonDigest  string
	NewDaemonBuild   domain.Digest
	RequireExecution bool
	TakenAt          time.Time
	DatabasePath     string
}

type UpdateFinalMetadata struct {
	CheckpointSHA256 string
	FinalSHA256      string
	NewDaemonBuild   domain.Digest
	DrainID          int64
	Drain            domain.UpdateDrainTransition
	SchemaVersion    int
	SealedAt         time.Time
}

type ProvisionalUpdate struct {
	RequireExecution bool
	ExpectedDrain    UpdateDrainLogEntry
	FinalDBPath      string
	FinalSHA256      string
}

func UpdateCheckpointDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), UpdateCheckpointDirName)
}

func UpdateRecoveryPending(dbPath string) (bool, error) {
	undoPending, err := UpdateUndoPending(dbPath)
	if err != nil || undoPending {
		return undoPending, err
	}
	checkpointDir := UpdateCheckpointDir(dbPath)
	swapped, err := pathExists(filepath.Join(checkpointDir, updateCheckpointSwappedFile))
	if err != nil || !swapped {
		return false, err
	}
	for _, name := range []string{
		updateCheckpointDBFile,
		updateCheckpointFinalEnvFile,
		updateCheckpointFinalDBFile,
	} {
		exists, err := pathExists(filepath.Join(checkpointDir, name))
		if err != nil || exists {
			return exists, err
		}
	}
	return false, nil
}

func PrepareProvisionalUpdate(
	ctx context.Context, dbPath string, build domain.Digest, now time.Time,
) (*ProvisionalUpdate, error) {
	undoPending, err := UpdateUndoPending(dbPath)
	if err != nil {
		return nil, err
	}
	if undoPending {
		return nil, fmt.Errorf("an interrupted update undo is pending for %s; finish undo-update before starting the daemon", dbPath)
	}
	checkpointDir := UpdateCheckpointDir(dbPath)
	swapped, err := pathExists(filepath.Join(checkpointDir, updateCheckpointSwappedFile))
	if err != nil {
		return nil, err
	}
	if !swapped {
		return nil, nil
	}
	dbMarker, err := pathExists(filepath.Join(checkpointDir, updateCheckpointDBFile))
	if err != nil {
		return nil, err
	}
	finalEnvPath := filepath.Join(checkpointDir, updateCheckpointFinalEnvFile)
	finalEnvExists, err := pathExists(finalEnvPath)
	if err != nil {
		return nil, err
	}
	finalDBPath := filepath.Join(checkpointDir, updateCheckpointFinalDBFile)
	finalDBExists, err := pathExists(finalDBPath)
	if err != nil {
		return nil, err
	}
	if !dbMarker && !finalEnvExists && !finalDBExists {
		return nil, nil
	}
	meta, legacy, err := parseUpdateEnv(filepath.Join(checkpointDir, updateCheckpointEnvFile))
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	if legacy {
		return nil, nil
	}
	if err := checkCheckpointDatabasePath(meta.DatabasePath, dbPath); err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	checkpointDBPath := filepath.Join(checkpointDir, updateCheckpointDBFile)
	if err := requireRegularFile(checkpointDBPath, "checkpoint"); err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	if err := checkFileSHA256(checkpointDBPath, meta.CheckpointSHA256); err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	checkpointLog, err := ReadUpdateDrainLog(ctx, checkpointDBPath)
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	if len(checkpointLog) == 0 || checkpointLog[len(checkpointLog)-1].Transition.State != domain.UpdateDrainDraining {
		return nil, errors.New("pending update checkpoint: checkpoint database does not end in a draining transition")
	}
	held := checkpointLog[len(checkpointLog)-1]
	checkpointSchema, err := ReadSchemaVersion(ctx, checkpointDBPath)
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: read checkpoint schema version: %w", err)
	}
	liveLog, err := ReadUpdateDrainLog(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	if err := CheckUpdateUndo(checkpointLog, liveLog); err != nil {
		if errors.Is(err, ErrUpdateDrainLifted) {
			return nil, nil
		}
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	if build != meta.NewDaemonBuild {
		return nil, fmt.Errorf("pending update checkpoint targets build %s, not %s", meta.NewDaemonBuild, build)
	}
	if held.Transition.Build == build {
		return nil, fmt.Errorf("pending update checkpoint drain was requested by this build %s", build)
	}
	if finalEnvExists {
		finalMeta, err := verifySealedFinalCopy(ctx, finalEnvPath, finalDBPath, meta, checkpointLog, checkpointSchema)
		if err != nil {
			return nil, fmt.Errorf("pending update checkpoint: %w", err)
		}
		return &ProvisionalUpdate{
			RequireExecution: meta.RequireExecution,
			ExpectedDrain:    held,
			FinalDBPath:      finalDBPath,
			FinalSHA256:      finalMeta.FinalSHA256,
		}, nil
	}
	liveSchema, err := ReadSchemaVersion(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: read live schema version: %w", err)
	}
	if liveSchema != checkpointSchema {
		return nil, fmt.Errorf("pending update checkpoint: live schema version %d differs from checkpoint schema version %d before final sealing",
			liveSchema, checkpointSchema)
	}
	started, err := hasNewDaemonStartForBuild(ctx, checkpointDBPath, dbPath, build)
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	if started {
		return nil, fmt.Errorf("pending update checkpoint: build %s already recorded a start on %s without a sealed pre-migration copy",
			build, dbPath)
	}
	finalSHA, err := sealFinalOldSchemaCopy(ctx, dbPath, checkpointDir, meta, checkpointLog, checkpointSchema, now)
	if err != nil {
		return nil, fmt.Errorf("pending update checkpoint: %w", err)
	}
	return &ProvisionalUpdate{
		RequireExecution: meta.RequireExecution,
		ExpectedDrain:    held,
		FinalDBPath:      finalDBPath,
		FinalSHA256:      finalSHA,
	}, nil
}

func sealFinalOldSchemaCopy(
	ctx context.Context,
	dbPath, checkpointDir string,
	meta UpdateCheckpointMetadata,
	checkpointLog []UpdateDrainLogEntry,
	checkpointSchema int,
	now time.Time,
) (string, error) {
	finalDBTmp := filepath.Join(checkpointDir, updateCheckpointFinalDBTmpFile)
	finalDBPath := filepath.Join(checkpointDir, updateCheckpointFinalDBFile)
	finalEnvTmp := filepath.Join(checkpointDir, updateCheckpointFinalEnvTmpFile)
	finalEnvPath := filepath.Join(checkpointDir, updateCheckpointFinalEnvFile)
	if err := removeFiles(finalDBTmp, finalEnvTmp, finalDBPath); err != nil {
		return "", err
	}
	if err := CopyDatabaseFile(ctx, dbPath, finalDBTmp); err != nil {
		return "", fmt.Errorf("seal pre-migration database copy: %w", err)
	}
	finalSHA, err := fileSHA256Hex(finalDBTmp)
	if err != nil {
		return "", errors.Join(fmt.Errorf("hash pre-migration database copy: %w", err), os.Remove(finalDBTmp))
	}
	finalSchema, err := ReadSchemaVersion(ctx, finalDBTmp)
	if err != nil {
		return "", errors.Join(fmt.Errorf("verify pre-migration database copy schema: %w", err), os.Remove(finalDBTmp))
	}
	if finalSchema != checkpointSchema {
		return "", errors.Join(
			fmt.Errorf("pre-migration database copy has schema %d, want %d", finalSchema, checkpointSchema),
			os.Remove(finalDBTmp),
		)
	}
	finalLog, err := ReadUpdateDrainLog(ctx, finalDBTmp)
	if err != nil {
		return "", errors.Join(fmt.Errorf("verify pre-migration database copy drain log: %w", err), os.Remove(finalDBTmp))
	}
	if err := CheckUpdateUndo(checkpointLog, finalLog); err != nil {
		return "", errors.Join(fmt.Errorf("verify pre-migration database copy lineage: %w", err), os.Remove(finalDBTmp))
	}
	if err := syncFile(finalDBTmp); err != nil {
		return "", errors.Join(fmt.Errorf("sync pre-migration database copy: %w", err), os.Remove(finalDBTmp))
	}
	if err := os.Rename(finalDBTmp, finalDBPath); err != nil {
		return "", errors.Join(fmt.Errorf("publish pre-migration database copy: %w", err), os.Remove(finalDBTmp))
	}
	if err := syncDir(checkpointDir); err != nil {
		return "", err
	}
	held := checkpointLog[len(checkpointLog)-1]
	if now.IsZero() {
		now = time.Now()
	}
	envBody := fmt.Sprintf(
		"CHECKPOINT_SHA256=%s\nFINAL_SHA256=%s\nNEW_DAEMON_BUILD=%s\nDRAIN_ID=%d\nDRAIN_STATE=%s\nDRAIN_BUILD=%s\nDRAIN_FORCED=%t\nDRAIN_OCCURRED_AT=%s\nSCHEMA_VERSION=%d\nSEALED_AT=%s\n",
		meta.CheckpointSHA256,
		finalSHA,
		meta.NewDaemonBuild,
		held.ID,
		held.Transition.State,
		held.Transition.Build,
		held.Transition.Forced,
		formatTime(held.Transition.OccurredAt),
		checkpointSchema,
		now.UTC().Format(time.RFC3339),
	)
	if err := writeSyncedFile(finalEnvTmp, finalEnvPath, []byte(envBody), 0o600); err != nil {
		return "", fmt.Errorf("publish pre-migration metadata: %w", err)
	}
	if err := syncDir(checkpointDir); err != nil {
		return "", err
	}
	return finalSHA, nil
}

func verifySealedFinalCopy(
	ctx context.Context,
	finalEnvPath, finalDBPath string,
	meta UpdateCheckpointMetadata,
	checkpointLog []UpdateDrainLogEntry,
	checkpointSchema int,
) (UpdateFinalMetadata, error) {
	finalMeta, err := parseFinalEnv(finalEnvPath)
	if err != nil {
		return UpdateFinalMetadata{}, err
	}
	if finalMeta.CheckpointSHA256 != meta.CheckpointSHA256 {
		return UpdateFinalMetadata{}, fmt.Errorf("final.env binds checkpoint %s, not %s",
			finalMeta.CheckpointSHA256, meta.CheckpointSHA256)
	}
	if finalMeta.NewDaemonBuild != meta.NewDaemonBuild {
		return UpdateFinalMetadata{}, fmt.Errorf("final.env targets build %s, not %s",
			finalMeta.NewDaemonBuild, meta.NewDaemonBuild)
	}
	if finalMeta.SchemaVersion != checkpointSchema {
		return UpdateFinalMetadata{}, fmt.Errorf("final.env schema version %d differs from checkpoint schema version %d",
			finalMeta.SchemaVersion, checkpointSchema)
	}
	held := checkpointLog[len(checkpointLog)-1]
	if finalMeta.DrainID != held.ID || !sameDrainTransition(finalMeta.Drain, held.Transition) {
		return UpdateFinalMetadata{}, fmt.Errorf("final.env drain transition %d disagrees with checkpoint drain transition %d",
			finalMeta.DrainID, held.ID)
	}
	if err := requireRegularFile(finalDBPath, "sealed pre-migration copy"); err != nil {
		return UpdateFinalMetadata{}, err
	}
	if err := checkFileSHA256(finalDBPath, finalMeta.FinalSHA256); err != nil {
		return UpdateFinalMetadata{}, fmt.Errorf("sealed pre-migration copy: %w", err)
	}
	finalSchema, err := ReadSchemaVersion(ctx, finalDBPath)
	if err != nil {
		return UpdateFinalMetadata{}, fmt.Errorf("read sealed pre-migration copy schema version: %w", err)
	}
	if finalSchema != checkpointSchema {
		return UpdateFinalMetadata{}, fmt.Errorf("sealed pre-migration copy schema version %d differs from checkpoint schema version %d",
			finalSchema, checkpointSchema)
	}
	finalLog, err := ReadUpdateDrainLog(ctx, finalDBPath)
	if err != nil {
		return UpdateFinalMetadata{}, err
	}
	if err := CheckUpdateUndo(checkpointLog, finalLog); err != nil {
		return UpdateFinalMetadata{}, fmt.Errorf("sealed pre-migration copy lineage: %w", err)
	}
	return finalMeta, nil
}

func parseEnvFile(path string) (map[string]string, error) {
	file, err := os.Open(path) //nolint:gosec // G304: checkpoint metadata in daemon state dir
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	values := map[string]string{}
	scanner := bufio.NewScanner(file)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("%s:%d: malformed entry", path, lineNo)
		}
		if _, dup := values[key]; dup {
			return nil, fmt.Errorf("%s:%d: duplicate key %q", path, lineNo, key)
		}
		values[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return values, nil
}

func parseUpdateEnv(path string) (UpdateCheckpointMetadata, bool, error) {
	values, err := parseEnvFile(path)
	if err != nil {
		return UpdateCheckpointMetadata{}, false, err
	}
	_, hasVersion := values["CHECKPOINT_VERSION"]
	_, hasBuild := values["NEW_DAEMON_BUILD"]
	_, hasRequire := values["REQUIRE_EXECUTION"]
	_, hasDBPath := values["DATABASE_PATH"]
	if !hasVersion && !hasBuild && !hasRequire && !hasDBPath {
		sha := strings.ToLower(values["CHECKPOINT_SHA256"])
		if !isHexSHA256(sha) {
			return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid CHECKPOINT_SHA256 %q", path, values["CHECKPOINT_SHA256"])
		}
		digest := strings.ToLower(values["NEW_DAEMON_DIGEST"])
		if !isHexSHA256(digest) {
			return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid NEW_DAEMON_DIGEST %q", path, values["NEW_DAEMON_DIGEST"])
		}
		return UpdateCheckpointMetadata{
			Version:          1,
			CheckpointSHA256: sha,
			NewDaemonDigest:  digest,
		}, true, nil
	}
	if values["CHECKPOINT_VERSION"] != updateCheckpointVersionV2 {
		return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: unsupported CHECKPOINT_VERSION %q",
			path, values["CHECKPOINT_VERSION"])
	}
	sha := strings.ToLower(values["CHECKPOINT_SHA256"])
	if !isHexSHA256(sha) {
		return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid CHECKPOINT_SHA256 %q", path, values["CHECKPOINT_SHA256"])
	}
	digest := strings.ToLower(values["NEW_DAEMON_DIGEST"])
	if !isHexSHA256(digest) {
		return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid NEW_DAEMON_DIGEST %q", path, values["NEW_DAEMON_DIGEST"])
	}
	build := domain.Digest(values["NEW_DAEMON_BUILD"])
	if !contentaddr.Valid(string(build)) {
		return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid NEW_DAEMON_BUILD %q", path, values["NEW_DAEMON_BUILD"])
	}
	var requireExecution bool
	switch values["REQUIRE_EXECUTION"] {
	case "true":
		requireExecution = true
	case "false":
		requireExecution = false
	default:
		return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid REQUIRE_EXECUTION %q", path, values["REQUIRE_EXECUTION"])
	}
	var takenAt time.Time
	if raw := values["CHECKPOINT_TAKEN_AT"]; raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: invalid CHECKPOINT_TAKEN_AT %q: %w", path, raw, err)
		}
		takenAt = parsed.UTC()
	}
	dbPath := values["DATABASE_PATH"]
	if !filepath.IsAbs(dbPath) {
		return UpdateCheckpointMetadata{}, false, fmt.Errorf("%s: DATABASE_PATH %q is not absolute", path, dbPath)
	}
	return UpdateCheckpointMetadata{
		Version:          2,
		CheckpointSHA256: sha,
		NewDaemonDigest:  digest,
		NewDaemonBuild:   build,
		RequireExecution: requireExecution,
		TakenAt:          takenAt,
		DatabasePath:     dbPath,
	}, false, nil
}

func parseFinalEnv(path string) (UpdateFinalMetadata, error) {
	values, err := parseEnvFile(path)
	if err != nil {
		return UpdateFinalMetadata{}, err
	}
	checkpointSHA := strings.ToLower(values["CHECKPOINT_SHA256"])
	if !isHexSHA256(checkpointSHA) {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid CHECKPOINT_SHA256", path)
	}
	finalSHA := strings.ToLower(values["FINAL_SHA256"])
	if !isHexSHA256(finalSHA) {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid FINAL_SHA256", path)
	}
	newBuild := domain.Digest(values["NEW_DAEMON_BUILD"])
	if !contentaddr.Valid(string(newBuild)) {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid NEW_DAEMON_BUILD", path)
	}
	drainID, err := strconv.ParseInt(values["DRAIN_ID"], 10, 64)
	if err != nil || drainID <= 0 {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid DRAIN_ID", path)
	}
	drainState := domain.UpdateDrainState(values["DRAIN_STATE"])
	if drainState != domain.UpdateDrainDraining {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: DRAIN_STATE is %q, want draining", path, drainState)
	}
	drainBuild := domain.Digest(values["DRAIN_BUILD"])
	if !contentaddr.Valid(string(drainBuild)) {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid DRAIN_BUILD", path)
	}
	var forced bool
	switch values["DRAIN_FORCED"] {
	case "true":
		forced = true
	case "false":
		forced = false
	default:
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid DRAIN_FORCED", path)
	}
	occurredAt, err := parseTime(values["DRAIN_OCCURRED_AT"])
	if err != nil {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid DRAIN_OCCURRED_AT: %w", path, err)
	}
	schemaVersion, err := strconv.Atoi(values["SCHEMA_VERSION"])
	if err != nil || schemaVersion <= 0 {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid SCHEMA_VERSION", path)
	}
	sealedAt, err := time.Parse(time.RFC3339, values["SEALED_AT"])
	if err != nil {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: invalid SEALED_AT: %w", path, err)
	}
	transition := domain.UpdateDrainTransition{
		State:      drainState,
		Build:      drainBuild,
		Forced:     forced,
		OccurredAt: occurredAt,
	}
	if err := transition.Validate(); err != nil {
		return UpdateFinalMetadata{}, fmt.Errorf("%s: %w", path, err)
	}
	return UpdateFinalMetadata{
		CheckpointSHA256: checkpointSHA,
		FinalSHA256:      finalSHA,
		NewDaemonBuild:   newBuild,
		DrainID:          drainID,
		Drain:            transition,
		SchemaVersion:    schemaVersion,
		SealedAt:         sealedAt.UTC(),
	}, nil
}

func isHexSHA256(raw string) bool {
	decoded, err := hex.DecodeString(raw)
	return err == nil && len(decoded) == sha256.Size
}

func fileSHA256Hex(path string) (string, error) {
	file, err := os.Open(path) //nolint:gosec // G304: daemon-owned checkpoint path
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func requireRegularFile(path, label string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s %s is not a regular file", label, path)
	}
	return nil
}

func checkCheckpointDatabasePath(recorded, actual string) error {
	if recorded == "" {
		return nil
	}
	canonRecorded, err := canonicalPathBestEffort(recorded)
	if err != nil {
		return fmt.Errorf("checkpoint DATABASE_PATH %s: %w", recorded, err)
	}
	canonActual, err := canonicalPathBestEffort(actual)
	if err != nil {
		return fmt.Errorf("database path %s: %w", actual, err)
	}
	if canonRecorded != canonActual {
		return fmt.Errorf("checkpoint DATABASE_PATH %s does not match %s", canonRecorded, canonActual)
	}
	return nil
}

func canonicalPathBestEffort(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return filepath.Clean(abs), nil
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

func countDaemonStartsForBuild(ctx context.Context, dbPath string, build domain.Digest) (int, error) {
	db, err := openSchemaAgnostic(dbPath)
	if err != nil {
		return 0, fmt.Errorf("inspect daemon starts of %s: %w", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	var tableCount int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'daemon_starts'`).
		Scan(&tableCount); err != nil {
		return 0, fmt.Errorf("inspect daemon starts of %s: %w", dbPath, err)
	}
	if tableCount == 0 {
		return 0, nil
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM daemon_starts WHERE build = ?`, string(build)).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect daemon starts of %s: %w", dbPath, err)
	}
	return count, nil
}

func hasNewDaemonStartForBuild(ctx context.Context, checkpointDBPath, liveDBPath string, build domain.Digest) (bool, error) {
	checkpointCount, err := countDaemonStartsForBuild(ctx, checkpointDBPath, build)
	if err != nil {
		return false, err
	}
	liveCount, err := countDaemonStartsForBuild(ctx, liveDBPath, build)
	if err != nil {
		return false, err
	}
	return liveCount > checkpointCount, nil
}

func writeSyncedFile(tmpPath, dstPath string, body []byte, mode os.FileMode) error {
	if err := removeFiles(tmpPath); err != nil {
		return err
	}
	file, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // G304: daemon-owned temp path
	if err != nil {
		return err
	}
	if _, err := file.Write(body); err != nil {
		return errors.Join(err, file.Close(), os.Remove(tmpPath))
	}
	if err := file.Sync(); err != nil {
		return errors.Join(err, file.Close(), os.Remove(tmpPath))
	}
	if err := file.Close(); err != nil {
		return errors.Join(err, os.Remove(tmpPath))
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return errors.Join(err, os.Remove(tmpPath))
	}
	return nil
}
