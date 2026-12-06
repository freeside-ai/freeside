package store

import (
	"context"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type agentClaimsRecord struct {
	InvocationID domain.InvocationID `json:"invocation_id"`
	Claims       []domain.AgentClaim `json:"claims"`
}

func (r agentClaimsRecord) Validate() error {
	if r.InvocationID == "" {
		return fmt.Errorf("agent claims invocation_id: %w", domain.ErrEmptyID)
	}
	if len(r.Claims) == 0 {
		return fmt.Errorf("agent claims %q: %w", r.InvocationID, domain.ErrEmptyField)
	}
	for i, claim := range r.Claims {
		if err := claim.Validate(); err != nil {
			return fmt.Errorf("agent claims %q claim %d: %w", r.InvocationID, i, err)
		}
	}
	return nil
}

const putAgentClaimsSQL = `
INSERT INTO agent_claims (invocation_id, entity_version, as_of_revision, body)
VALUES (?, 1, ?, ?)
ON CONFLICT (invocation_id) DO NOTHING`

func (tx *WriteTx) PutAgentClaims(ctx context.Context, id domain.InvocationID, claims []domain.AgentClaim) error {
	body, err := encode(agentClaimsRecord{InvocationID: id, Claims: claims})
	if err != nil {
		return fmt.Errorf("put agent claims %q: %w", id, err)
	}
	if err := tx.putImmutable(ctx, putAgentClaimsSQL,
		[]any{id, tx.asOfRevision, body},
		`SELECT body FROM agent_claims WHERE invocation_id = ?`, []any{id}, body); err != nil {
		return fmt.Errorf("put agent claims %q: %w", id, err)
	}
	return nil
}

func (tx *ReadTx) GetAgentClaims(ctx context.Context, id domain.InvocationID) ([]domain.AgentClaim, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx,
		`SELECT body FROM agent_claims WHERE invocation_id = ?`, id).Scan(&body)
	if err != nil {
		return nil, fmt.Errorf("get agent claims %q: %w", id, notFoundOr(err))
	}
	record, err := decode[agentClaimsRecord](body)
	if err != nil {
		return nil, fmt.Errorf("get agent claims %q: %w", id, err)
	}
	if record.InvocationID != id {
		return nil, fmt.Errorf("get agent claims %q: %w", id, errRowInconsistent)
	}
	return record.Claims, nil
}
