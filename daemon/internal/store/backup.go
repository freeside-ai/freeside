package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type BackupHealthContext struct {
	ServerState
	SchemaVersion int
}

type BackupHealthSource interface {
	BackupHealth(context.Context, BackupHealthContext) (domain.BackupHealth, error)
}

type BackupHealthSourceFunc func(context.Context, BackupHealthContext) (domain.BackupHealth, error)

func (f BackupHealthSourceFunc) BackupHealth(
	ctx context.Context, state BackupHealthContext,
) (domain.BackupHealth, error) {
	return f(ctx, state)
}

func (s *Store) BackupHealth(ctx context.Context) (domain.BackupHealth, error) {
	return s.BackupHealthWithSource(ctx, s.backupHealthSource)
}

func (s *Store) BackupHealthWithSource(ctx context.Context, source BackupHealthSource) (domain.BackupHealth, error) {
	if source == nil {
		return domain.BackupHealth{}, domain.ErrBackupHealthUnavailable
	}
	var health domain.BackupHealth
	err := s.Read(ctx, func(tx *ReadTx) error {
		state, err := tx.backupHealthContext(ctx)
		if err != nil {
			return err
		}
		health, err = source.BackupHealth(ctx, state)
		return err
	})
	if err != nil {
		return domain.BackupHealth{}, fmt.Errorf("query backup health: %w", err)
	}
	if err := health.Validate(); err != nil {
		return domain.BackupHealth{}, fmt.Errorf("query backup health: %w", err)
	}
	return health, nil
}

func (tx *ReadTx) backupHealthContext(ctx context.Context) (BackupHealthContext, error) {
	state, err := tx.ServerState(ctx)
	if err != nil {
		return BackupHealthContext{}, err
	}
	var schemaVersion int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).
		Scan(&schemaVersion); err != nil {
		return BackupHealthContext{}, fmt.Errorf("read schema version: %w", err)
	}
	return BackupHealthContext{ServerState: state, SchemaVersion: schemaVersion}, nil
}
