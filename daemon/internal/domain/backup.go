package domain

import (
	"fmt"
	"time"
)

type BackupCheckpoint struct {
	CheckpointID           string     `json:"checkpoint_id"`
	SyncEpoch              string     `json:"sync_epoch"`
	ServerRevision         int64      `json:"server_revision"`
	SQLiteSnapshotDigest   Digest     `json:"sqlite_snapshot_digest"`
	ArtifactManifestDigest Digest     `json:"artifact_manifest_digest"`
	CreatedAt              time.Time  `json:"created_at"`
	CompletedAt            time.Time  `json:"completed_at"`
	RestoreTestedAt        *time.Time `json:"restore_tested_at"`
}

func (c BackupCheckpoint) Validate() error {
	switch {
	case c.CheckpointID == "":
		return fmt.Errorf("backup checkpoint checkpoint_id: %w", ErrEmptyID)
	case c.SyncEpoch == "":
		return fmt.Errorf("backup checkpoint sync_epoch: %w", ErrEmptyField)
	case c.SQLiteSnapshotDigest == "":
		return fmt.Errorf("backup checkpoint sqlite_snapshot_digest: %w", ErrEmptyField)
	case c.ArtifactManifestDigest == "":
		return fmt.Errorf("backup checkpoint artifact_manifest_digest: %w", ErrEmptyField)
	case c.CreatedAt.IsZero():
		return fmt.Errorf("backup checkpoint created_at: %w", ErrMissingTimestamp)
	case c.CompletedAt.IsZero():
		return fmt.Errorf("backup checkpoint completed_at: %w", ErrMissingTimestamp)
	case c.CreatedAt.Location() != time.UTC:
		return fmt.Errorf("backup checkpoint created_at: %w", ErrTimestampNotUTC)
	case c.CompletedAt.Location() != time.UTC:
		return fmt.Errorf("backup checkpoint completed_at: %w", ErrTimestampNotUTC)
	case c.CompletedAt.Before(c.CreatedAt):
		return fmt.Errorf("backup checkpoint completed_at: %w", ErrTimestampOutOfOrder)
	}
	if c.RestoreTestedAt != nil {
		switch {
		case c.RestoreTestedAt.Location() != time.UTC:
			return fmt.Errorf("backup checkpoint restore_tested_at: %w", ErrTimestampNotUTC)
		case c.RestoreTestedAt.Before(c.CompletedAt):
			return fmt.Errorf("backup checkpoint restore_tested_at: %w", ErrTimestampOutOfOrder)
		}
	}
	return nil
}

type BackupHealthStatus string

const (
	BackupHealthHealthy   BackupHealthStatus = "healthy"
	BackupHealthUnhealthy BackupHealthStatus = "unhealthy"
)

var AllBackupHealthStatuses = []BackupHealthStatus{
	BackupHealthHealthy,
	BackupHealthUnhealthy,
}

func (s BackupHealthStatus) valid() bool {
	switch s {
	case BackupHealthHealthy, BackupHealthUnhealthy:
		return true
	default:
		return false
	}
}

type BackupHealth struct {
	Encryption         BackupHealthStatus `json:"encryption"`
	CheckpointCurrency BackupHealthStatus `json:"checkpoint_currency"`
	ArtifactClosure    BackupHealthStatus `json:"artifact_closure"`
	RestoreTestAge     BackupHealthStatus `json:"restore_test_age"`
}

func (h BackupHealth) Validate() error {
	for _, dimension := range []struct {
		name   string
		status BackupHealthStatus
	}{
		{"encryption", h.Encryption},
		{"checkpoint_currency", h.CheckpointCurrency},
		{"artifact_closure", h.ArtifactClosure},
		{"restore_test_age", h.RestoreTestAge},
	} {
		if !dimension.status.valid() {
			return fmt.Errorf("backup health %s %q: %w",
				dimension.name, dimension.status, ErrInvalidBackupHealthStatus)
		}
	}
	return nil
}

func (h BackupHealth) RequireHealthy() error {
	if err := h.Validate(); err != nil {
		return err
	}
	switch h.Encryption {
	case BackupHealthHealthy:
	case BackupHealthUnhealthy:
		return ErrCheckpointNotEncrypted
	}
	switch h.CheckpointCurrency {
	case BackupHealthHealthy:
	case BackupHealthUnhealthy:
		return ErrCheckpointNotCurrent
	}
	switch h.ArtifactClosure {
	case BackupHealthHealthy:
	case BackupHealthUnhealthy:
		return ErrArtifactClosureIncomplete
	}
	switch h.RestoreTestAge {
	case BackupHealthHealthy:
		return nil
	case BackupHealthUnhealthy:
		return ErrRestoreTestStale
	}
	return ErrInvalidBackupHealthStatus
}
