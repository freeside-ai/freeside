package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// uncordonedCheckRefusedPrefix names the notice of a verification whose
// uncordoned class the project's settings no longer allow
// (productionQuarantineOccurrenceID).
const uncordonedCheckRefusedPrefix = "uncordoned-check-refused-"

// uncordonedCheckRefused is a verification whose candidate an uncordoned run
// helped write, while the project's current settings don't allow the class
// its checks need. It is retryable and unwraps to errCordonedCheckUnavailable:
// the verification holds under backend_not_conformant, with a notice naming
// the settings, until they are on again. Its commands never run as a weaker
// class or in another room.
type uncordonedCheckRefused struct {
	class domain.RunnerBackendClass
	// settings are the project settings the class needs that are off, by
	// name.
	settings []string
}

func (e *uncordonedCheckRefused) Error() string {
	return fmt.Sprintf("the project's %s setting doesn't allow the candidate's class %s",
		strings.Join(e.settings, " and "), e.class)
}

func (e *uncordonedCheckRefused) Unwrap() error { return errCordonedCheckUnavailable }

// uncordonedCheckRefusedReason is the notice's operator-facing reason.
func uncordonedCheckRefusedReason(refused *uncordonedCheckRefused) string {
	return fmt.Sprintf("An uncordoned run helped write this candidate, so its commands are checked only as %s, "+
		"which needs the project's %s setting on. The verification waits under backend_not_conformant. "+
		"Turn it on to let the verification continue, or stop the task.",
		refused.class, strings.Join(refused.settings, " and "))
}

// uncordonedSettingsOff names the project settings class needs that project
// has off.
func uncordonedSettingsOff(project ProjectAuthority, class domain.RunnerBackendClass) []string {
	var off []string
	if class.NeedsSimulator() && !project.Simulator {
		off = append(off, string(domain.ProjectSectionSimulator))
	}
	if class.NeedsDesktopControl() && !project.DesktopControl {
		off = append(off, string(domain.ProjectSectionDesktopControl))
	}
	return off
}

// admitUncordonedCheck is the Tier A gate that admits task's verification,
// whose recipe has commands commands, to run them as check launches of class,
// the uncordoned class of the runs that wrote its candidate (candidateRoute),
// on a host open to it, holding one place in that host's cordoned count until
// releaseCordonedChecks proves every check ended. What it re-checks, on every
// call:
//
//   - the class is an uncordoned one, which no host command of its candidate
//     may run below;
//   - the job is the task's own verification invocation, never one a ward
//     role runs under, and the operating mode is attended_dev or unattended
//     (checkJob);
//   - the project's current settings allow every resource the class needs;
//   - the host isn't on the daemon owner's account, is open, and under
//     unattended operation holds a passed proof of the class's configuration
//     that declares its floor (placeUncordoned), and this process has a port
//     to it;
//   - in one write transaction: the task's execution is open, and
//     store.AdmitCheckOffers re-checks the run account, the proof, the count,
//     and that no other run holds the Simulator or the desktop, or keeps the
//     place an open admission already holds.
//
// Settings that don't allow the class return *uncordonedCheckRefused. No host
// that can take the check, and a full one, return the
// *domain.CordonedLaunchCapError that names the hosts and what closes each;
// the verification joins no launch order for either. Every other refusal
// unwraps to errCordonedCheckUnavailable. A grant clears the
// cordoned_launch_cap or backend_not_conformant hold it recorded under the
// invocation.
func (e *Engine) admitUncordonedCheck(
	ctx context.Context, task productionPublicationTask, class domain.RunnerBackendClass, commands int,
) (domain.CordonedCheckAdmission, error) {
	invocationID := task.verificationInvocationID()
	if !class.Uncordoned() {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("uncordoned check %s as %q: %w",
			invocationID, class, domain.ErrInvalidCordonedCheck)
	}
	mode, err := e.checkJob(task)
	if err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	project, err := e.projectAuthority(ctx, task.ProjectID)
	if err != nil {
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "its project's settings can't be read", err)
	}
	if off := uncordonedSettingsOff(project, class); len(off) != 0 {
		return domain.CordonedCheckAdmission{}, fmt.Errorf("uncordoned check %s: %w",
			invocationID, &uncordonedCheckRefused{class: class, settings: off})
	}
	placements, closed, err := e.placeUncordoned(ctx, mode, class)
	if err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	floor, err := domain.RequiredCapabilities(mode, class, nil)
	if err != nil {
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the mode has no minimum for the class", err)
	}
	offers := store.CordonedCheckOffers{Closed: closed}
	admittedAt := e.admission.now().UTC()
	for _, placement := range placements {
		if e.cordonedChecks[placement.host] == nil {
			closed[placement.host] = []domain.ExecutionHostCondition{domain.ExecutionHostUnreachable}
			continue
		}
		declared, err := exec.CheckDeclaredCapabilities(
			string(class), exec.NewCapabilitySet(placement.capabilities...), floor)
		if err != nil {
			return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the host's proof is below the minimum", err)
		}
		offers.Offers = append(offers.Offers, store.CordonedCheckOffer{
			Admission: domain.CordonedCheckAdmission{
				InvocationID: invocationID, RunID: task.RunID,
				IsolationClass: class, ExecutionHostID: placement.host,
				// An attended launch binds no configuration, as a writer's
				// doesn't.
				BackendConfigurationDigest: cmp.Or(placement.digest, domain.UnboundBackendConfigurationDigest),
				OperatingMode:              mode, Commands: commands, AdmittedAt: admittedAt,
			},
			Capabilities: declared.Declared.Snapshot(),
		})
	}
	if len(offers.Offers) == 0 {
		var hold domain.CordonedLaunchHold
		for _, host := range slices.Sorted(maps.Keys(closed)) {
			hold.Hosts = append(hold.Hosts, domain.CordonedLaunchHost{HostID: host, Conditions: closed[host]})
		}
		return domain.CordonedCheckAdmission{}, fmt.Errorf("uncordoned check %s: %w",
			invocationID, errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: hold}))
	}
	return e.admitCheckOffers(ctx, task, offers)
}
