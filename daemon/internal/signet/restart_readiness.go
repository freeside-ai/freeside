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
	out, _, _, err := s.RestartReadinessReport(ctx, domain.KeepCordonedNone)
	return out, err
}

func (s *Service) UpdateRestartReadiness(ctx context.Context) (RestartReadinessResponse, int, error) {
	out, _, kept, err := s.RestartReadinessReport(ctx, domain.KeepCordonedAllHosts)
	return out, kept, err
}

func (s *Service) RestartReadinessReport(
	ctx context.Context, keep domain.KeepCordonedLaunches,
) (RestartReadinessResponse, []store.RestartBlockerDetail, int, error) {
	var running []store.RestartBlockerDetail
	if s.runningWork != nil {
		running = s.runningWork()
	}
	var report store.RestartReadinessReport
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		report, err = tx.RestartReadinessReport(ctx, s.now().UTC(), running, keep)
		return err
	}); err != nil {
		return RestartReadinessResponse{}, nil, 0, fmt.Errorf("restart readiness: %w", err)
	}
	readiness := report.Readiness
	out := RestartReadinessResponse{
		Ready: readiness.Ready, Blockers: readiness.Blockers, AsOf: readiness.AsOf,
	}
	if readiness.Drain != nil {
		out.Drain = &UpdateDrainResponse{Since: readiness.Drain.OccurredAt, Forced: readiness.Drain.Forced}
	}
	return out, report.Details, report.CordonedLaunchesKept, nil
}

func (h httpHandler) getRestartReadiness(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	readiness, err := h.service.RestartReadiness(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, readiness)
}
