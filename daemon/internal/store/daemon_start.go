package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type crashLoopHold struct{}

func (crashLoopHold) Error() string { return "launches held after repeated daemon crashes" }
func (crashLoopHold) Unwrap() error { return ErrExecutionPauseInForce }

var ErrCrashLoopHoldInForce error = crashLoopHold{}

func (tx *WriteTx) RecordDaemonStart(ctx context.Context, at time.Time, build domain.Digest) (id int64, fresh bool, err error) {
	if at.IsZero() {
		return 0, false, domain.ErrMissingTimestamp
	}
	if !contentaddr.Valid(string(build)) {
		return 0, false, domain.ErrInvalidDigest
	}
	err = tx.tx.QueryRowContext(ctx, `
INSERT INTO daemon_starts (process_started_at, build) VALUES (?, ?)
ON CONFLICT (process_started_at) DO NOTHING RETURNING id`, formatTime(at), build).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.tx.ExecContext(ctx, `
UPDATE daemon_starts SET clean_stopped_at = NULL WHERE process_started_at = ?`, formatTime(at))
		return 0, false, err
	}
	return id, err == nil, err
}

func (tx *InternalTx) RecordCleanStop(ctx context.Context, startedAt, stoppedAt time.Time) error {
	if startedAt.IsZero() || stoppedAt.IsZero() {
		return domain.ErrMissingTimestamp
	}
	var id int64
	return tx.tx.QueryRowContext(ctx, `
UPDATE daemon_starts SET clean_stopped_at = ? WHERE process_started_at = ? RETURNING id`,
		formatTime(stoppedAt), formatTime(startedAt)).Scan(&id)
}

func (tx *ReadTx) RecentDaemonStarts(ctx context.Context) ([]domain.DaemonStart, error) {
	rows, err := tx.tx.QueryContext(ctx, `
SELECT process_started_at, clean_stopped_at IS NOT NULL FROM daemon_starts ORDER BY id DESC LIMIT ?`,
		domain.CrashLoopStartCount)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var starts []domain.DaemonStart
	for rows.Next() {
		var at string
		var start domain.DaemonStart
		if err := rows.Scan(&at, &start.StoppedCleanly); err != nil {
			return nil, err
		}
		start.StartedAt, err = parseTime(at)
		if err != nil {
			return nil, err
		}
		starts = append(starts, start)
	}
	return starts, rows.Err()
}

func (s *Store) CrashLoopHoldInForce(ctx context.Context) (bool, error) {
	var held bool
	err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		held, err = tx.CrashLoopHoldInForce(ctx)
		return err
	})
	return held, err
}

func (s *Store) WaitForCrashLoopResume(ctx context.Context) error {
	for {
		changed := s.RevisionChanged()
		held, err := s.CrashLoopHoldInForce(ctx)
		if err != nil || !held {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (tx *ReadTx) CrashLoopHoldInForce(ctx context.Context) (bool, error) {
	items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == domain.CrashLoopCode {
			return true, nil
		}
	}
	return false, nil
}
