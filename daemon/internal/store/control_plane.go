package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *ReadTx) ControlPlane(ctx context.Context) (domain.ControlPlane, error) {
	var plane domain.ControlPlane
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT control_plane_id, mode FROM control_plane WHERE id = 1`).
		Scan(&plane.ID, &plane.Mode); err != nil {
		return domain.ControlPlane{}, fmt.Errorf("get control plane: %w", err)
	}
	if err := plane.Validate(); err != nil {
		return domain.ControlPlane{}, err
	}
	return plane, nil
}

func (tx *InternalTx) SetControlPlaneMode(ctx context.Context, mode domain.ControlPlaneMode) error {
	plane, err := tx.ControlPlane(ctx)
	if err != nil {
		return fmt.Errorf("set control plane mode: %w", err)
	}
	plane.Mode = mode
	if err := plane.Validate(); err != nil {
		return fmt.Errorf("set control plane mode: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, `UPDATE control_plane SET mode = ? WHERE id = 1`, plane.Mode); err != nil {
		return fmt.Errorf("set control plane mode: %w", err)
	}
	return nil
}

const selectEnrolledHostSQL = `SELECT id, public_key, enrolled_at FROM enrolled_hosts`

func (tx *ReadTx) EnrolledHost(ctx context.Context, id domain.EnrolledHostID) (domain.EnrolledHost, error) {
	host, err := scanEnrolledHost(tx.tx.QueryRowContext(ctx, selectEnrolledHostSQL+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.EnrolledHost{}, fmt.Errorf("enrolled host %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return domain.EnrolledHost{}, fmt.Errorf("get enrolled host %q: %w", id, err)
	}
	return host, nil
}

func (tx *ReadTx) ListEnrolledHosts(ctx context.Context) ([]domain.EnrolledHost, error) {
	rows, err := tx.tx.QueryContext(ctx, selectEnrolledHostSQL+` ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list enrolled hosts: %w", err)
	}
	hosts := []domain.EnrolledHost{}
	for rows.Next() {
		host, err := scanEnrolledHost(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list enrolled hosts: %w", err)
		}
		hosts = append(hosts, host)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list enrolled hosts: %w", err)
	}
	return hosts, nil
}

func scanEnrolledHost(row interface{ Scan(...any) error }) (domain.EnrolledHost, error) {
	var (
		host       domain.EnrolledHost
		enrolledAt string
	)
	if err := row.Scan(&host.ID, &host.PublicKey, &enrolledAt); err != nil {
		return domain.EnrolledHost{}, err
	}
	at, err := parseTime(enrolledAt)
	if err != nil {
		return domain.EnrolledHost{}, fmt.Errorf("enrolled host %q enrolled_at: %w", host.ID, err)
	}
	host.EnrolledAt = at
	if err := host.Validate(); err != nil {
		return domain.EnrolledHost{}, err
	}
	return host, nil
}

func (tx *InternalTx) AddEnrolledHost(ctx context.Context, host domain.EnrolledHost) error {
	if err := host.Validate(); err != nil {
		return fmt.Errorf("add enrolled host: %w", err)
	}
	var taken bool
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM enrolled_hosts WHERE id = ? OR public_key = ?)`, host.ID, host.PublicKey).
		Scan(&taken); err != nil {
		return fmt.Errorf("add enrolled host %q: %w", host.ID, err)
	}
	if taken {
		return fmt.Errorf("add enrolled host %q: %w", host.ID, domain.ErrEnrolledHostExists)
	}
	if _, err := tx.tx.ExecContext(ctx,
		`INSERT INTO enrolled_hosts (id, public_key, enrolled_at) VALUES (?, ?, ?)`,
		host.ID, host.PublicKey, formatTime(host.EnrolledAt)); err != nil {
		return fmt.Errorf("add enrolled host %q: %w", host.ID, err)
	}
	return nil
}
