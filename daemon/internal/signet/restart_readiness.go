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
	var running map[domain.RestartBlockerKind]int
	if s.runningWork != nil {
		running = s.runningWork()
	}
	var readiness domain.RestartReadiness
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		readiness, err = tx.RestartReadiness(ctx, s.now().UTC(), running)
		return err
	}); err != nil {
		return RestartReadinessResponse{}, fmt.Errorf("restart readiness: %w", err)
	}
	out := RestartReadinessResponse{
		Ready: readiness.Ready, Blockers: readiness.Blockers, AsOf: readiness.AsOf,
	}
	if readiness.Drain != nil {
		out.Drain = &UpdateDrainResponse{Since: readiness.Drain.OccurredAt, Forced: readiness.Drain.Forced}
	}
	return out, nil
}

func (h httpHandler) getRestartReadiness(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	readiness, err := h.service.RestartReadiness(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, readiness)
}
