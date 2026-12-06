package store

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const touchDeviceActivitySQL = `
INSERT INTO device_activity (device_id, last_seen_at)
VALUES (?1, ?2)
ON CONFLICT (device_id) DO UPDATE SET last_seen_at = excluded.last_seen_at
WHERE excluded.last_seen_at - device_activity.last_seen_at >= ?3`

func (tx *InternalTx) TouchDeviceActivity(ctx context.Context, id domain.DeviceID, at time.Time, minInterval time.Duration) error {
	if id == "" {
		return fmt.Errorf("touch device activity: device id: %w", domain.ErrEmptyID)
	}
	if _, err := tx.tx.ExecContext(ctx, touchDeviceActivitySQL,
		id, at.UTC().UnixNano(), minInterval.Nanoseconds()); err != nil {
		return fmt.Errorf("touch device activity %q: %w", id, err)
	}
	return nil
}

func (tx *ReadTx) ListDeviceActivity(ctx context.Context) (map[domain.DeviceID]time.Time, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT device_id, last_seen_at FROM device_activity`)
	if err != nil {
		return nil, fmt.Errorf("list device activity: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[domain.DeviceID]time.Time{}
	for rows.Next() {
		var (
			id         string
			lastSeenAt int64
		)
		if err := rows.Scan(&id, &lastSeenAt); err != nil {
			return nil, fmt.Errorf("list device activity: %w", err)
		}
		out[domain.DeviceID(id)] = time.Unix(0, lastSeenAt).UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list device activity: %w", err)
	}
	return out, nil
}
