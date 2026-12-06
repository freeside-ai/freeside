package signet

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const runProjectionHealthIDPrefix = "system-health-run-projection-"

func runProjectionHealthID(runID domain.RunID) domain.ItemID {
	return domain.ItemID(runProjectionHealthIDPrefix + string(runID))
}

func (s *Service) convergeRunProjectionHealth(ctx context.Context, excluded []excludedRun) {
	var open []domain.AttentionItem
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		open = runProjectionHealthOpenItems(items)
		return nil
	}); err != nil {
		s.logger.Warn("run projection health converge: read open items", "error", err)
		return
	}
	if len(excluded) == 0 && len(open) == 0 {
		return
	}

	excludedRuns := make(map[domain.RunID]bool, len(excluded))
	openRuns := make(map[domain.RunID]bool, len(open))
	for _, item := range open {
		if item.Subject.RunID != nil {
			openRuns[*item.Subject.RunID] = true
		}
	}

	for _, run := range excluded {
		excludedRuns[run.id] = true
		if openRuns[run.id] {
			continue
		}
		var names *domain.DisplayNames
		if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			names, err = tx.DisplayNamesFor(ctx, run.projectID, domain.Subject{
				Type: domain.SubjectRun, ID: domain.SubjectID(run.id), RunID: &run.id,
			})
			return err
		}); err != nil {
			s.logger.Warn("run projection health converge: derive display names",
				"run", run.id, "error", err)
			continue
		}
		item, err := newRunProjectionHealthItem(run, s.now().UTC(), names)
		if err != nil {
			s.logger.Warn("run projection health converge: build item",
				"run", run.id, "error", err)
			continue
		}
		if err := s.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.PutAttentionItem(ctx, item)
		}); err != nil {
			s.logger.Warn("run projection health converge: mint item",
				"run", run.id, "error", err)
		}
	}

	for _, item := range open {
		if item.Subject.RunID != nil && excludedRuns[*item.Subject.RunID] {
			continue
		}
		resolved := item
		resolved.ItemVersion++
		resolved, err := resolved.ConcludeByDaemon(domain.ConcludedByDaemon, s.now().UTC(),
			"Resolved when the run's records projected cleanly again.", nil)
		if err != nil {
			s.logger.Warn("run projection health converge: resolve item",
				"item", item.ID, "error", err)
			continue
		}
		if err := s.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.PutAttentionItem(ctx, resolved)
		}); err != nil {
			s.logger.Warn("run projection health converge: resolve item",
				"item", item.ID, "error", err)
		}
	}
}

func runProjectionHealthOpenItems(items []domain.AttentionItem) []domain.AttentionItem {
	var out []domain.AttentionItem
	for _, item := range items {
		if strings.HasPrefix(string(item.ID), runProjectionHealthIDPrefix) {
			out = append(out, item)
		}
	}
	return out
}

func newRunProjectionHealthItem(
	run excludedRun, createdAt time.Time, displayNames *domain.DisplayNames,
) (domain.AttentionItem, error) {
	runID := run.id
	posture := domain.HealthPostureAdvisory
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        runProjectionHealthID(runID),
		ProjectID: run.projectID,
		Subject: domain.Subject{
			Type:  domain.SubjectRun,
			ID:    domain.SubjectID(runID),
			RunID: &runID,
		},
		Type:     domain.AttentionSystemHealth,
		Priority: domain.PriorityHigh,
		Reason: fmt.Sprintf(
			"Run %s is excluded from listings: its observation projection "+
				"contradicts durable authority and cannot be served. "+
				"Inspect the daemon logs for the integrity contradiction.",
			runID),
		RequestedDecision: []domain.Action{domain.ActionRunDoctor, domain.ActionAcknowledge},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "run_projection_contradiction", Impairs: domain.ImpairedCapabilityRunVisibility,
		},
		DisplayNames:      displayNames,
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		CreatedAt:         &createdAt,
		Posture:           &posture,
		Status:            domain.StatusOpen,
	}, nil)
}
