package domain_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestUncordonedClass pins the one class each combination of settings maps
// to, and that a launch with neither stays cordoned.
func TestUncordonedClass(t *testing.T) {
	cases := []struct {
		simulator, desktop bool
		want               domain.RunnerBackendClass
	}{
		{false, false, ""},
		{true, false, domain.BackendUncordonedSimulatorHostProcess},
		{false, true, domain.BackendUncordonedDesktopHostProcess},
		{true, true, domain.BackendUncordonedSimulatorDesktopHostProcess},
	}
	for _, tc := range cases {
		got, ok := domain.UncordonedClass(tc.simulator, tc.desktop)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("UncordonedClass(%v, %v) = %q, %v; want %q", tc.simulator, tc.desktop, got, ok, tc.want)
			continue
		}
		if ok && (!got.Uncordoned() || !got.RunsUnderCordon() ||
			got.NeedsSimulator() != tc.simulator || got.NeedsDesktopControl() != tc.desktop) {
			t.Errorf("%s predicates disagree with settings (%v, %v)", got, tc.simulator, tc.desktop)
		}
	}
	if domain.BackendCordonedHostProcess.Uncordoned() || !domain.BackendCordonedHostProcess.RunsUnderCordon() {
		t.Error("the cordoned class must run under the cordon and not read as uncordoned")
	}
	if domain.BackendFreshVMReadOnlyVolumeHandoff.RunsUnderCordon() {
		t.Error("the warded class must not run under the cordon")
	}
}
