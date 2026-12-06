package engine

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type ProjectReadinessGate func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) error

func requireProjectReady(
	ctx context.Context, gate ProjectReadinessGate, tx *store.ReadTx, project domain.ProjectID,
) error {
	if gate == nil {
		return nil
	}
	return gate(ctx, tx, project)
}

func waiveWriterImage(gate ProjectReadinessGate) ProjectReadinessGate {
	if gate == nil {
		return nil
	}
	return func(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) error {
		err := gate(ctx, tx, project)
		var notReady *domain.ProjectNotReadyError
		if errors.As(err, &notReady) && notReady.OnlyNotPassed(domain.ProjectReadinessWriterImage) {
			return nil
		}
		return err
	}
}

func WithProjectReadinessGate(gate ProjectReadinessGate) Option {
	return func(e *Engine) error {
		if gate == nil {
			return errors.New("engine project readiness gate: nil function")
		}
		e.readinessGate = gate
		return nil
	}
}
