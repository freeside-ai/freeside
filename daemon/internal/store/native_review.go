package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	insertNativeReviewObservationSQL = `INSERT INTO native_review_observations
		(repository_id, pr_number, provider, kind, native_id, body, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	latestNativeReviewObservationSQL = `SELECT repository_id, pr_number, provider, kind, native_id, body, observed_at
		FROM native_review_observations
		WHERE repository_id = ? AND pr_number = ? AND provider = ? AND kind = ? AND native_id = ?
		ORDER BY id DESC LIMIT 1`
	listNativeReviewObservationsSQL = `SELECT repository_id, pr_number, provider, kind, native_id, body, observed_at
		FROM native_review_observations
		WHERE repository_id = ? AND pr_number = ?
		ORDER BY id`
)

func (tx *InternalTx) AppendNativeReviewObservation(ctx context.Context, o domain.NativeReviewObservation) (bool, error) {
	body, err := encode(o)
	if err != nil {
		return false, fmt.Errorf("append native review observation: %w", err)
	}
	latest, err := tx.scanNativeReviewObservation(tx.tx.QueryRowContext(ctx, latestNativeReviewObservationSQL,
		o.RepositoryID, o.PRNumber, string(o.Provider), string(o.Kind), o.NativeID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("append native review observation %s#%d %s/%d: %w",
			o.Repo, o.PRNumber, o.Kind, o.NativeID, err)
	default:
		if !o.MaterialChangeFrom(latest) {
			return false, nil
		}
	}
	if _, err := tx.tx.ExecContext(ctx, insertNativeReviewObservationSQL,
		o.RepositoryID, o.PRNumber, string(o.Provider), string(o.Kind), o.NativeID,
		body, formatTime(o.ObservedAt)); err != nil {
		return false, fmt.Errorf("append native review observation %s#%d %s/%d: %w",
			o.Repo, o.PRNumber, o.Kind, o.NativeID, err)
	}
	return true, nil
}

func (tx *ReadTx) scanNativeReviewObservation(sc scanner) (domain.NativeReviewObservation, error) {
	var (
		repositoryID, nativeID int64
		prNumber               int64
		provider, kind         string
		observedAt             string
		body                   []byte
	)
	if err := sc.Scan(&repositoryID, &prNumber, &provider, &kind, &nativeID, &body, &observedAt); err != nil {
		return domain.NativeReviewObservation{}, err
	}
	o, err := decode[domain.NativeReviewObservation](body)
	if err != nil {
		return domain.NativeReviewObservation{}, err
	}
	if o.RepositoryID != repositoryID || int64(o.PRNumber) != prNumber ||
		string(o.Provider) != provider || string(o.Kind) != kind || o.NativeID != nativeID ||
		formatTime(o.ObservedAt) != observedAt {
		return domain.NativeReviewObservation{}, errRowInconsistent
	}
	return o, nil
}

func (tx *ReadTx) LatestNativeReviewObservation(
	ctx context.Context, repositoryID int64, prNumber int,
	provider domain.NativeReviewProvider, kind domain.NativeReviewKind, nativeID int64,
) (domain.NativeReviewObservation, error) {
	o, err := tx.scanNativeReviewObservation(tx.tx.QueryRowContext(ctx, latestNativeReviewObservationSQL,
		repositoryID, prNumber, string(provider), string(kind), nativeID))
	if err != nil {
		return domain.NativeReviewObservation{}, fmt.Errorf("latest native review observation %d#%d %s/%d: %w",
			repositoryID, prNumber, kind, nativeID, notFoundOr(err))
	}
	return o, nil
}

func (tx *ReadTx) ListNativeReviewObservations(
	ctx context.Context, repositoryID int64, prNumber int,
) ([]domain.NativeReviewObservation, error) {
	rows, err := tx.tx.QueryContext(ctx, listNativeReviewObservationsSQL, repositoryID, prNumber)
	if err != nil {
		return nil, fmt.Errorf("list native review observations %d#%d: %w", repositoryID, prNumber, err)
	}
	defer func() { _ = rows.Close() }()
	var observations []domain.NativeReviewObservation
	for rows.Next() {
		o, err := tx.scanNativeReviewObservation(rows)
		if err != nil {
			return nil, fmt.Errorf("list native review observations %d#%d: %w", repositoryID, prNumber, err)
		}
		observations = append(observations, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list native review observations %d#%d: %w", repositoryID, prNumber, err)
	}
	return observations, nil
}
