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

const uncordonedCheckRefusedPrefix = "uncordoned-check-refused-"

type uncordonedCheckRefused struct {
	class    domain.RunnerBackendClass
	settings []string
}

func (e *uncordonedCheckRefused) Error() string {
	return fmt.Sprintf("the project's %s setting doesn't allow the candidate's class %s",
		strings.Join(e.settings, " and "), e.class)
}

func (e *uncordonedCheckRefused) Unwrap() error { return errCordonedCheckUnavailable }

func uncordonedCheckRefusedReason(refused *uncordonedCheckRefused) string {
	return fmt.Sprintf("An uncordoned run helped write this candidate, so its commands are checked only as %s, "+
		"which needs the project's %s setting on. The verification waits under backend_not_conformant. "+
		"Turn it on to let the verification continue, or stop the task.",
		refused.class, strings.Join(refused.settings, " and "))
}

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
				BackendConfigurationDigest: cmp.Or(placement.digest, domain.UnboundBackendConfigurationDigest),
				OperatingMode:              mode, Commands: commands, Places: 1, AdmittedAt: admittedAt,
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
