package engine

import (
	"context"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// verificationRoute is where a candidate's host commands run
// (docs/plan.md §5.7, Cordoned Verification). The zero value "" is invalid
// by design.
type verificationRoute string

const (
	// routeSlotExecutor runs macos_host commands on the credential-free
	// host executor's slots.
	routeSlotExecutor verificationRoute = "slot_executor"
	// routeSelfCheck runs them as cordoned check launches.
	routeSelfCheck verificationRoute = "self_check"
	// routeUncordonedCheck runs them as check launches of the uncordoned class
	// the rule names with the route, on a host that takes it.
	routeUncordonedCheck verificationRoute = "uncordoned_check"
	// routeHold runs no command: the verification waits under
	// errCordonedCheckUnavailable.
	routeHold verificationRoute = "hold"
)

// candidateRoute is the Tier A selection rule that decides which room
// verifies task's candidate's host commands, from the daemon's own record of
// the runs that wrote it, read in one transaction. The recipe and the
// candidate never pick. It reads the run's execution admission records,
// immutable history, so no later policy change hides a writer, and the
// run's sealed successor chain, re-checked against each stored successor. It
// returns the class the route's checks run as, "" for a route with none.
func (w *productionPublicationWorkflow) candidateRoute(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (verificationRoute, domain.RunnerBackendClass, error) {
	var (
		admissions []domain.ExecutionAdmission
		chain      []domain.PublicationSuccessor
	)
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if admissions, err = tx.ListRunExecutionAdmissionRecords(ctx, task.RunID); err != nil {
			return err
		}
		chain, err = tx.PublicationSuccessorChain(ctx, task.RunID)
		return err
	}); err != nil {
		return "", "", err
	}
	route, class := selectVerificationRoute(task.RunID, binding.recipeBinding != nil, admissions, chain)
	return route, class, nil
}

// selectVerificationRoute applies the rule to one run's record. The writers
// are the admissions of invocations a writing ward role runs under: the
// production writer, remediation rounds, and operator feedback returns
// (wardInvocationRole), never a specifier, reviewer, or verifier. A hand-back
// successor anywhere in the chain means the head carries a change no
// Freeside run wrote.
//
//   - Any writer of a class that isn't cordoned, warded, or uncordoned
//     holds, with or without an image: the rule names no room for it.
//   - Any uncordoned writer sends the candidate to uncordoned checks, with or
//     without an image and whoever else wrote it, a hand-back included: such
//     a run's code runs only where those settings are honored. The class
//     covers every resource any of its uncordoned writers had.
//   - A project with no image (noImage) self-checks every candidate, an
//     adopted head included: it has no ward room and no other room to send
//     a command to.
//   - A project with an image self-checks a candidate that only cordoned
//     writers wrote and no hand-back adopted. A warded writer, a hand-back,
//     or no writer keeps the slot executor.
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
		// The other classes, and a backend that names no class, have no room.
		unnamed = true
	}
	handBack := slices.ContainsFunc(chain, func(successor domain.PublicationSuccessor) bool {
		return successor.Origin == domain.PublicationSuccessorHandBack
	})
	uncordoned, anyUncordoned := domain.UncordonedClass(simulator, desktop)
	switch {
	case unnamed:
		return routeHold, ""
	case anyUncordoned:
		return routeUncordonedCheck, uncordoned
	case noImage, cordoned && !warded && !handBack:
		return routeSelfCheck, domain.BackendCordonedHostProcess
	}
	return routeSlotExecutor, ""
}
