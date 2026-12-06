package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	insertRoutingPolicySQL = `
INSERT INTO routing_policies (revision, source, set_by, set_at, lineup_revision, drain_first_account, body)
VALUES (?, ?, ?, ?, ?, ?, ?)`
)

func (tx *WriteTx) AppendRoutingPolicy(
	ctx context.Context, in domain.RoutingPolicyInput, setAt time.Time,
) (domain.RoutingPolicy, error) {
	var last int
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(revision), 0) FROM routing_policies`).Scan(&last); err != nil {
		return domain.RoutingPolicy{}, fmt.Errorf("append routing policy: %w", err)
	}
	policy, err := domain.NewRoutingPolicy(in, last+1, setAt)
	if err != nil {
		return domain.RoutingPolicy{}, fmt.Errorf("append routing policy: %w", err)
	}
	body, err := encode(policy)
	if err != nil {
		return domain.RoutingPolicy{}, fmt.Errorf("append routing policy: %w", err)
	}
	var drainFirst sql.NullString
	if policy.DrainFirstAccount != nil {
		drainFirst = sql.NullString{String: string(*policy.DrainFirstAccount), Valid: true}
	}
	if _, err := tx.tx.ExecContext(ctx, insertRoutingPolicySQL, policy.Revision, policy.Source, policy.SetBy,
		formatTime(policy.SetAt), policy.LineupRevision, drainFirst, body); err != nil {
		return domain.RoutingPolicy{}, fmt.Errorf("append routing policy: %w", err)
	}
	return policy, nil
}

func (tx *ReadTx) CurrentRoutingPolicy(ctx context.Context) (domain.RoutingPolicy, error) {
	policy, err := scanRoutingPolicy(tx.tx.QueryRowContext(ctx,
		`SELECT body FROM routing_policies ORDER BY revision DESC LIMIT 1`))
	if err != nil {
		return domain.RoutingPolicy{}, fmt.Errorf("current routing policy: %w", notFoundOr(err))
	}
	return policy, nil
}

func (tx *ReadTx) RoutingPolicyRevisions(ctx context.Context) ([]domain.RoutingPolicy, error) {
	policies, err := queryAll(ctx, tx.tx, scanRoutingPolicy,
		`SELECT body FROM routing_policies ORDER BY revision`)
	if err != nil {
		return nil, fmt.Errorf("list routing policies: %w", err)
	}
	if policies == nil {
		return []domain.RoutingPolicy{}, nil
	}
	return policies, nil
}

func scanRoutingPolicy(row scanner) (domain.RoutingPolicy, error) {
	var body []byte
	if err := row.Scan(&body); err != nil {
		return domain.RoutingPolicy{}, err
	}
	return decode[domain.RoutingPolicy](body)
}
