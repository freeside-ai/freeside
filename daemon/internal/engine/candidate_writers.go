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

func (w *productionPublicationWorkflow) bindMovedMode(
	ctx context.Context, binding productionBinding,
) (productionBinding, error) {
	binding.movedMode = ""
	if binding.recipeBinding != nil || w.projectAuthority == nil {
		return binding, nil
	}
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		project, err := w.projectAuthority(ctx, tx, binding.run.ProjectID)
		if err != nil {
			return fmt.Errorf("project %q authority: %w", binding.run.ProjectID, err)
		}
		if !project.MovedToCordoned || project.RecipeBinding != nil {
			return nil
		}
		answer, err := readTaskMode(ctx, tx, binding.run, project)
		if answer.movedToCordoned {
			binding.movedMode = answer.mode
		}
		return err
	}); err != nil {
		return productionBinding{}, verificationGateError(ctx, err)
	}
	return binding, nil
}

func (b productionBinding) checksOnly() bool {
	return b.recipeBinding != nil || b.movedMode == domain.ExecutionModeCordoned
}

func (w *productionPublicationWorkflow) candidateRoute(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (verificationRoute, domain.RunnerBackendClass, bool, error) {
	var (
		route        verificationRoute
		class        domain.RunnerBackendClass
		macOSOnSlots bool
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
		route, class = selectVerificationRoute(task.RunID, binding.checksOnly(),
			binding.movedMode == domain.ExecutionModeWard, admissions, chain)
		if route != routeSelfCheck || binding.recipeBinding != nil {
			return nil
		}
		slots, err := w.slotVerificationSet(ctx, tx, task.RunID)
		if err != nil {
			return err
		}
		switch {
		case slots && binding.checksOnly():
			macOSOnSlots = true
		case slots:
			route, class = routeSlotExecutor, ""
		}
		return nil
	}); err != nil {
		return "", "", false, err
	}
	return route, class, macOSOnSlots, nil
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
	run domain.RunID, checksOnly, wardMode bool,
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
	case checksOnly, cordoned && !warded && !handBack && !wardMode:
		return routeSelfCheck, domain.BackendCordonedHostProcess
	}
	return routeSlotExecutor, ""
}

func wardInvocationRole(runID domain.RunID, id domain.InvocationID) (domain.RoleName, bool) {
	switch {
	case id == productionInvocationID(runID):
		return domain.RoleImplementer, true
	case domain.HasOperatorFeedbackInvocationPrefix(id):
		return domain.RoleRemediator, true
	}
	if _, ok := remediationRoundForInvocation(runID, id); ok {
		return domain.RoleRemediator, true
	}
	if specRun, ok := domain.SpecificationRunIDFromInvocationID(id); ok && specRun == runID {
		return domain.RoleSpecifier, true
	}
	return "", false
}
