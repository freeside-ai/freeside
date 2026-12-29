package engine

import (
	"context"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func AdvisorRoute(ctx context.Context, tx *store.ReadTx, tree agenttree.Tree, now time.Time) (RoleAgent, error) {
	lineup, err := tree.ResolveLineup()
	if err != nil {
		return RoleAgent{}, err
	}
	policy, _, err := policyInEffect(ctx, tx, now)
	if err != nil {
		return RoleAgent{}, err
	}
	var order []routeCandidate
	agents := map[domain.ClientEnrollmentID]RoleAgent{}
	for _, line := range lineup.AdvisorLines() {
		candidate, ok, err := resolveRouteCandidate(ctx, tx, line.TaskLineSelection())
		if err != nil {
			return RoleAgent{}, err
		}
		if !ok {
			continue
		}
		a, err := resolveNames(ctx, tx, tree, line.Names, lineupText(line))
		if err != nil {
			return RoleAgent{}, err
		}
		if a.Enrollment.CredentialMode != domain.CredentialSubscriptionContained || a.Enrollment.AuthMethod != domain.AuthMethodSetupToken || a.Route.BillingMode != "subscription" || a.Enrollment.HarnessClient != domain.HarnessClientClaudeCode {
			continue
		}
		a.Line = line
		if err := a.readGeneration(ctx, tx, domain.DaemonHostID); err != nil {
			return RoleAgent{}, err
		}
		if err := a.requireUnmarked(ctx, tx); err != nil {
			return RoleAgent{}, err
		}
		order = append(order, candidate)
		agents[candidate.enrollment] = a
	}
	choice, err := pickRoute(ctx, tx, policy, order, now)
	if err != nil {
		return RoleAgent{}, err
	}
	if choice == nil {
		return RoleAgent{}, ErrAgentNotAdmissible
	}
	selected := choice.candidate
	marks, err := poolMarks(ctx, tx, selected.pool, selected.selection.ModelID, now)
	if err != nil {
		return RoleAgent{}, err
	}
	if len(marks) > 0 {
		return RoleAgent{}, ErrQuotaWindowExhausted
	}
	return agents[selected.enrollment], nil
}
