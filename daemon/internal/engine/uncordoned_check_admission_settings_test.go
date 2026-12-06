package engine

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestUncordonedCheckAdmissionNamesEachSettingTheClassNeedsOff(t *testing.T) {
	t.Parallel()
	simulator, desktop := string(domain.ProjectSectionSimulator), string(domain.ProjectSectionDesktopControl)
	for _, tc := range []struct {
		class   domain.RunnerBackendClass
		project ProjectAuthority
		want    []string
	}{
		{domain.BackendUncordonedSimulatorHostProcess, ProjectAuthority{}, []string{simulator}},
		{domain.BackendUncordonedSimulatorHostProcess, ProjectAuthority{Simulator: true}, nil},
		{domain.BackendUncordonedDesktopHostProcess, ProjectAuthority{Simulator: true}, []string{desktop}},
		{domain.BackendUncordonedDesktopHostProcess, ProjectAuthority{DesktopControl: true}, nil},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, ProjectAuthority{}, []string{simulator, desktop}},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, ProjectAuthority{Simulator: true}, []string{desktop}},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, ProjectAuthority{Simulator: true, DesktopControl: true}, nil},
	} {
		if got := uncordonedSettingsOff(tc.project, tc.class); !slices.Equal(got, tc.want) {
			t.Errorf("%s with simulator %t, desktop %t: settings off = %q, want %q",
				tc.class, tc.project.Simulator, tc.project.DesktopControl, got, tc.want)
		}
	}
}
