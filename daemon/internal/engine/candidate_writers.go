package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type verificationRoute string

const (
	routeSlotExecutor    verificationRoute = "slot_executor"
	routeSelfCheck       verificationRoute = "self_check"
	routeUncordonedCheck verificationRoute = "uncordoned_check"
	routeHold            verificationRoute = "hold"
)

func (w *productionPublicationWorkflow) candidateRoute(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (verificationRoute, domain.RunnerBackendClass, error) {
	var (
		route verificationRoute
		class domain.RunnerBackendClass
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, task.RunID)
		if err != nil {
			return err
		}
		chain, err := tx.PublicationSuccessorChain(ctx, task.RunID)
		if err != nil {
			return err
		}
		noImage := binding.recipeBinding != nil
		route, class = selectVerificationRoute(task.RunID, noImage, admissions, chain)
		if route != routeSelfCheck || noImage {
			return nil
		}
		slots, err := w.slotVerificationSet(ctx, tx, task.RunID)
		if err != nil {
			return err
		}
		if slots {
			route, class = routeSlotExecutor, ""
		}
		return nil
	}); err != nil {
		return "", "", err
	}
	return route, class, nil
}

func (w *productionPublicationWorkflow) slotVerificationSet(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) (bool, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return false, err
	}
	if w.projectAuthority != nil {
		project, err := w.projectAuthority(ctx, tx, run.ProjectID)
		if err != nil {
			return false, fmt.Errorf("project %q authority: %w", run.ProjectID, err)
		}
		if project.RecipeBinding != nil || project.SlotVerification {
			return project.RecipeBinding == nil, nil
		}
	}
	setting, err := tx.TaskSlotVerification(ctx, run.TaskID)
	return setting != nil, err
}

func selectVerificationRoute(
	run domain.RunID, noImage bool,
	admissions []domain.ExecutionAdmission, chain []domain.PublicationSuccessor,
) (verificationRoute, domain.RunnerBackendClass) {
	var cordoned, warded, unnamed, simulator, desktop bool
	for _, admission := range admissions {
		role, writes := wardInvocationRole(run, admission.InvocationID)
		if !writes || role == domain.RoleSpecifier {
			continue
		}
		class := domain.RunnerBackendClass(admission.Backend)
		switch class {
		case domain.BackendCordonedHostProcess:
			cordoned = true
			continue
		case domain.BackendFreshVMReadOnlyVolumeHandoff:
			warded = true
			continue
		case domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess,
			domain.BackendUncordonedSimulatorDesktopHostProcess:
			simulator = simulator || class.NeedsSimulator()
			desktop = desktop || class.NeedsDesktopControl()
			continue
		case domain.BackendCredentialFreeHostVerification:
		}
		unnamed = true
	}
	handBack := slices.ContainsFunc(chain, func(successor domain.PublicationSuccessor) bool {
		return successor.Origin == domain.PublicationSuccessorHandBack
	})
	uncordoned, anyUncordoned := domain.UncordonedClass(simulator, desktop)
	switch {
	case unnamed:
		return routeHold, ""
	case anyUncordoned && !warded:
		return routeUncordonedCheck, uncordoned
	case noImage, cordoned && !warded && !handBack:
		return routeSelfCheck, domain.BackendCordonedHostProcess
	}
	return routeSlotExecutor, ""
}
