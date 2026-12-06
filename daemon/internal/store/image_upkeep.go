package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	recordImageUpkeepRefusalSQL = `
INSERT INTO image_upkeep_refusals (id, repository_id, harness, tip_sha, class, recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO NOTHING`
	getImageUpkeepRefusalSQL = `
SELECT body
FROM image_upkeep_refusals WHERE id = ?`
	listImageUpkeepRefusalsSQL = `
SELECT body
FROM image_upkeep_refusals WHERE repository_id = ? ORDER BY rowid`
	recordRepositoryTipObservationSQL = `
INSERT INTO repository_tip_observations
    (repository_id, branch, tip_sha, observed_at, upkeep_tip_sha, body)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (repository_id) DO UPDATE SET
    branch = excluded.branch,
    tip_sha = excluded.tip_sha,
    observed_at = excluded.observed_at,
    upkeep_tip_sha = excluded.upkeep_tip_sha,
    body = excluded.body`
	getRepositoryTipObservationSQL = `
SELECT body
FROM repository_tip_observations WHERE repository_id = ?`
)

func (tx *InternalTx) RecordImageUpkeepRefusal(
	ctx context.Context, refusal domain.ImageUpkeepRefusal,
) (domain.ImageUpkeepRefusal, error) {
	body, err := encode(refusal)
	if err != nil {
		return domain.ImageUpkeepRefusal{}, fmt.Errorf("record image upkeep refusal %q: %w", refusal.ID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordImageUpkeepRefusalSQL,
		refusal.ID, refusal.RepositoryID, refusal.Harness, refusal.TipSHA, refusal.Class,
		formatTime(refusal.RecordedAt), body,
	); err != nil {
		return domain.ImageUpkeepRefusal{}, fmt.Errorf("record image upkeep refusal %q: %w", refusal.ID, err)
	}
	stored, err := tx.GetImageUpkeepRefusal(ctx, refusal.ID)
	if err != nil {
		return domain.ImageUpkeepRefusal{}, fmt.Errorf("record image upkeep refusal: %w", err)
	}
	return stored, nil
}

func (tx *ReadTx) GetImageUpkeepRefusal(
	ctx context.Context, id domain.Digest,
) (domain.ImageUpkeepRefusal, error) {
	refusal, err := scanImageUpkeepRefusal(tx.tx.QueryRowContext(ctx, getImageUpkeepRefusalSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ImageUpkeepRefusal{}, fmt.Errorf("get image upkeep refusal %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return domain.ImageUpkeepRefusal{}, fmt.Errorf("get image upkeep refusal %q: %w", id, err)
	}
	return refusal, nil
}

func (tx *ReadTx) ListImageUpkeepRefusals(
	ctx context.Context, repositoryID int64,
) ([]domain.ImageUpkeepRefusal, error) {
	rows, err := tx.tx.QueryContext(ctx, listImageUpkeepRefusalsSQL, repositoryID)
	if err != nil {
		return nil, fmt.Errorf("list image upkeep refusals for repository %d: %w", repositoryID, err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports deferred-close failures
	var refusals []domain.ImageUpkeepRefusal
	for rows.Next() {
		refusal, err := scanImageUpkeepRefusal(rows)
		if err != nil {
			return nil, fmt.Errorf("list image upkeep refusals for repository %d: %w", repositoryID, err)
		}
		refusals = append(refusals, refusal)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list image upkeep refusals for repository %d: %w", repositoryID, err)
	}
	return refusals, nil
}

func scanImageUpkeepRefusal(row scanner) (domain.ImageUpkeepRefusal, error) {
	var body []byte
	if err := row.Scan(&body); err != nil {
		return domain.ImageUpkeepRefusal{}, err
	}
	return decode[domain.ImageUpkeepRefusal](body)
}

func (tx *InternalTx) RecordRepositoryTipObservation(
	ctx context.Context, observation domain.RepositoryTipObservation,
) error {
	body, err := encode(observation)
	if err != nil {
		return fmt.Errorf("record repository tip observation %d: %w", observation.RepositoryID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordRepositoryTipObservationSQL,
		observation.RepositoryID, observation.Branch, observation.TipSHA,
		formatTime(observation.ObservedAt), nullableString(observation.UpkeepTipSHA), body,
	); err != nil {
		return fmt.Errorf("record repository tip observation %d: %w", observation.RepositoryID, err)
	}
	return nil
}

func (tx *ReadTx) GetRepositoryTipObservation(
	ctx context.Context, repositoryID int64,
) (domain.RepositoryTipObservation, bool, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, getRepositoryTipObservationSQL, repositoryID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.RepositoryTipObservation{}, false, nil
	}
	if err != nil {
		return domain.RepositoryTipObservation{}, false,
			fmt.Errorf("get repository tip observation %d: %w", repositoryID, err)
	}
	observation, err := decode[domain.RepositoryTipObservation](body)
	if err != nil {
		return domain.RepositoryTipObservation{}, false,
			fmt.Errorf("get repository tip observation %d: %w", repositoryID, err)
	}
	return observation, true, nil
}
