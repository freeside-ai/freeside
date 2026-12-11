package signet

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type RestartReadinessResponse struct {
	Ready    bool                    `json:"ready"`
	Drain    *UpdateDrainResponse    `json:"drain"`
	Blockers []domain.RestartBlocker `json:"blockers"`
	AsOf     time.Time               `json:"as_of"`
}

type UpdateDrainResponse struct {
	Since  time.Time `json:"since"`
	Forced bool      `json:"forced"`
}

func (s *Service) RestartReadiness(ctx context.Context) (RestartReadinessResponse, error) {
	out, _, err := s.readRestartReadiness(ctx, func(tx *store.ReadTx, now time.Time, running runningCounts) (domain.RestartReadiness, int, error) {
		readiness, err := tx.RestartReadiness(ctx, now, running)
		return readiness, 0, err
	})
	return out, err
}

func (s *Service) UpdateRestartReadiness(ctx context.Context) (RestartReadinessResponse, int, error) {
	return s.readRestartReadiness(ctx, func(tx *store.ReadTx, now time.Time, running runningCounts) (domain.RestartReadiness, int, error) {
		return tx.UpdateRestartReadiness(ctx, now, running)
	})
}

type runningCounts = map[domain.RestartBlockerKind]int

type readinessRead func(*store.ReadTx, time.Time, runningCounts) (domain.RestartReadiness, int, error)

func (s *Service) readRestartReadiness(ctx context.Context, read readinessRead) (RestartReadinessResponse, int, error) {
	var running runningCounts
	if s.runningWork != nil {
		running = s.runningWork()
	}
	var (
		readiness domain.RestartReadiness
		kept      int
	)
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		readiness, kept, err = read(tx, s.now().UTC(), running)
		return err
	}); err != nil {
		return RestartReadinessResponse{}, 0, fmt.Errorf("restart readiness: %w", err)
	}
	out := RestartReadinessResponse{
		Ready: readiness.Ready, Blockers: readiness.Blockers, AsOf: readiness.AsOf,
	}
	if readiness.Drain != nil {
		out.Drain = &UpdateDrainResponse{Since: readiness.Drain.OccurredAt, Forced: readiness.Drain.Forced}
	}
	return out, kept, nil
}

func (h httpHandler) getRestartReadiness(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	readiness, err := h.service.RestartReadiness(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, readiness)
}
