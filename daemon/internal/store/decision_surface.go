package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const insertDecisionSurfaceSQL = `
INSERT INTO attention_decision_surfaces (item_id, epoch, digest, body)
VALUES (?, ?, ?, ?)`

const advanceDecisionSurfaceSQL = `
UPDATE attention_decision_surfaces
SET epoch = ?, digest = ?, body = ?
WHERE item_id = ?`

func (tx *WriteTx) prepareDecisionSurface(
	ctx context.Context, item domain.AttentionItem, old *domain.AttentionItem,
) (domain.DecisionSurface, bool, bool, error) {
	if old == nil {
		surface, err := domain.NewDecisionSurface(item)
		return surface, true, true, err
	}
	current, err := tx.DecisionSurface(ctx, item.ID)
	if errors.Is(err, ErrNotFound) {
		return domain.DecisionSurface{}, false, false, errRowInconsistent
	}
	if err != nil {
		return domain.DecisionSurface{}, false, false, err
	}
	if !current.Matches(*old) || old.DecisionSurface != (domain.DecisionSurfaceRef{
		Epoch: current.Epoch, Digest: current.Digest,
	}) {
		return domain.DecisionSurface{}, false, false, errRowInconsistent
	}
	next, advanced, err := domain.NextDecisionSurface(current, item)
	if err != nil {
		return domain.DecisionSurface{}, false, false, err
	}
	if !advanced {
		return current, false, false, nil
	}
	if err := domain.ValidateDecisionSurfaceTransition(current, next); err != nil {
		return domain.DecisionSurface{}, false, false, mapTransition(err)
	}
	return next, false, true, nil
}

func (tx *WriteTx) persistDecisionSurface(
	ctx context.Context, surface domain.DecisionSurface, created, changed bool,
) error {
	if !changed {
		return nil
	}
	body, err := encode(surface)
	if err != nil {
		return err
	}
	if created {
		_, err = tx.tx.ExecContext(ctx, insertDecisionSurfaceSQL,
			surface.ItemID, surface.Epoch, surface.Digest, body)
		return err
	}
	_, err = tx.tx.ExecContext(ctx, advanceDecisionSurfaceSQL,
		surface.Epoch, surface.Digest, body, surface.ItemID)
	return err
}

func (tx *ReadTx) gateDecisionSurface(ctx context.Context, item domain.AttentionItem) error {
	surface, err := tx.DecisionSurface(ctx, item.ID)
	if errors.Is(err, ErrNotFound) {
		return errRowInconsistent
	}
	if err != nil {
		return err
	}
	if !surface.Matches(item) || item.DecisionSurface != (domain.DecisionSurfaceRef{
		Epoch: surface.Epoch, Digest: surface.Digest,
	}) {
		return errRowInconsistent
	}
	return nil
}

func (tx *ReadTx) DecisionSurface(ctx context.Context, itemID domain.ItemID) (domain.DecisionSurface, error) {
	var (
		epoch  int
		digest string
		body   []byte
	)
	err := ctx.Err()
	if d, ok := tx.attentionDetails[itemID]; ok {
		epoch, digest, body = d.epoch, d.digest, d.body
	} else {
		err = tx.tx.QueryRowContext(ctx,
			`SELECT epoch, digest, body FROM attention_decision_surfaces WHERE item_id = ?`, itemID,
		).Scan(&epoch, &digest, &body)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return domain.DecisionSurface{}, fmt.Errorf("get decision surface %q: %w", itemID, ErrNotFound)
	}
	if err != nil {
		return domain.DecisionSurface{}, fmt.Errorf("get decision surface %q: %w", itemID, err)
	}
	surface, err := decode[domain.DecisionSurface](body)
	if err != nil {
		return domain.DecisionSurface{}, fmt.Errorf("get decision surface %q: %w", itemID, err)
	}
	if surface.ItemID != itemID || surface.Epoch != epoch || string(surface.Digest) != digest {
		return domain.DecisionSurface{}, fmt.Errorf("get decision surface %q: %w", itemID, errRowInconsistent)
	}
	return surface, nil
}
