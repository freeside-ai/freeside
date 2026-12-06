package seedfixture

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var representativeInventory = Inventory{
	Projects: 2, Tasks: 6, Runs: 8, AttentionItems: 14, WorkUnitPRBindings: 2,
}

var OpenItemTypes = []domain.AttentionType{
	domain.AttentionSpecApproval, domain.AttentionExecutionFailure, domain.AttentionAgentQuestion,
	domain.AttentionReviewDiminishing, domain.AttentionReviewDispute, domain.AttentionReviewContradiction,
	domain.AttentionReviewConfiguration, domain.AttentionFindingAdjudication,
	domain.AttentionReadyForFinalReview, domain.AttentionPublishBlocked,
	domain.AttentionSystemHealth,
}

func seedRepresentative(ctx context.Context, st *store.Store) (Inventory, error) {
	s := seeder{ctx: ctx, st: st}
	if err := registerProjects(s, freesideProject, orioleProject); err != nil {
		return Inventory{}, fmt.Errorf("register projects: %w", err)
	}
	if err := seedAwaitingApproval(s); err != nil {
		return Inventory{}, err
	}
	failed, active, err := seedRetryCampaign(s)
	if err != nil {
		return Inventory{}, err
	}
	if _, err := s.publish(freesideProject, readyRunID, 654, 651, domain.DisplayName{
		Text: "Summarize review rounds on the card", Source: domain.DisplayNameSourceAgent,
	}, base.Add(-3*time.Hour)); err != nil {
		return Inventory{}, err
	}
	if _, err := seedCompletedRun(s); err != nil {
		return Inventory{}, err
	}
	verification, err := seedFailedVerification(s)
	if err != nil {
		return Inventory{}, err
	}
	if err := seedItems(s, failed, active, verification); err != nil {
		return Inventory{}, err
	}
	return representativeInventory, nil
}
