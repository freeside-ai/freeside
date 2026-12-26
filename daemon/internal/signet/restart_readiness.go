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

type RestartReadinessReport struct {
	Readiness            RestartReadinessResponse
	Details              []store.RestartBlockerDetail
	CordonedLaunchesKept int
	CordonedReviewsKept  int
}

func (s *Service) RestartReadiness(ctx context.Context) (RestartReadinessResponse, error) {
	report, err := s.RestartReadinessReport(ctx, domain.KeepCordonedNone, false)
	return report.Readiness, err
}

func (s *Service) UpdateRestartReadiness(ctx context.Context) (RestartReadinessResponse, int, error) {
	report, err := s.RestartReadinessReport(ctx, domain.KeepCordonedAllHosts, false)
	return report.Readiness, report.CordonedLaunchesKept, err
}

func (s *Service) RestartReadinessReport(
	ctx context.Context, keep domain.KeepCordonedLaunches, keepReviews bool,
) (RestartReadinessReport, error) {
	var running []store.RestartBlockerDetail
	if s.runningWork != nil {
		running = s.runningWork()
	}
	var report store.RestartReadinessReport
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		report, err = tx.RestartReadinessReport(ctx, s.now().UTC(), running, keep, keepReviews)
		return err
	}); err != nil {
		return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
	}
	readiness := report.Readiness
	if readiness.Ready && s.janitorQuiesced != nil && !s.janitorQuiesced() {
		var err error
		readiness, err = domain.NewRestartReadiness(readiness.Drain,
			map[domain.RestartBlockerKind]int{domain.RestartBlockerCredentialLease: 1}, readiness.AsOf)
		if err != nil {
			return RestartReadinessReport{}, fmt.Errorf("restart readiness: %w", err)
		}
		report.Details = append(report.Details, store.RestartBlockerDetail{
			Kind: domain.RestartBlockerCredentialLease, ID: "installation-janitor",
		})
	}
	out := RestartReadinessResponse{
		Ready: readiness.Ready, Blockers: readiness.Blockers, AsOf: readiness.AsOf,
	}
	if readiness.Drain != nil {
		out.Drain = &UpdateDrainResponse{Since: readiness.Drain.OccurredAt, Forced: readiness.Drain.Forced}
	}
	return RestartReadinessReport{
		Readiness:            out,
		Details:              report.Details,
		CordonedLaunchesKept: report.CordonedLaunchesKept,
		CordonedReviewsKept:  report.CordonedReviewsKept,
	}, nil
}

func (h httpHandler) getRestartReadiness(w http.ResponseWriter, r *http.Request, _ domain.DeviceID) {
	readiness, err := h.service.RestartReadiness(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Message: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, readiness)
}
