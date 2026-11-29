package cordon

import (
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestApprovalsRefuseLaunchesAndPasses shows the backend refuses a launch
// and a check, and the suite's preconditions fail, while the launching
// program holds either approval or the approvals can't be read, before
// either launch claims anything; a program holding neither launches.
func TestApprovalsRefuseLaunchesAndPasses(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		facts  HostFacts
		err    error
		reason string
	}{
		"neither":          {facts: HostFacts{DesktopSession: true, Console: true}},
		"screen recording": {facts: HostFacts{ScreenRecording: true}, reason: "holds the screen recording approval"},
		"accessibility":    {facts: HostFacts{Accessibility: true}, reason: "holds the accessibility approval"},
		"both": {
			facts:  HostFacts{ScreenRecording: true, Accessibility: true, Console: true},
			reason: "holds the screen recording and accessibility approval",
		},
		"unreadable": {err: errors.New("tccd went away"), reason: "tccd went away"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			synctest.Test(t, func(t *testing.T) {
				l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
				b := fakeBackend(t, cfg, l)
				b.facts = func() (HostFacts, error) { return tc.facts, tc.err }
				s := testSuite(t, b)
				_, launchErr := b.Launch(t.Context(), request("run-1"))
				_, checkErr := b.Check(t.Context(), checkRequest("check-1"))
				passErr := s.preconditions()
				if tc.reason == "" {
					if launchErr != nil || checkErr != nil || passErr != nil {
						t.Fatalf("Launch = %v, Check = %v, preconditions = %v, want each to pass", launchErr, checkErr, passErr)
					}
					return
				}
				for what, err := range map[string]error{"Launch": launchErr, "Check": checkErr, "preconditions": passErr} {
					var f *ConformanceFailure
					if !errors.As(err, &f) || f.Check != checkApprovals || !strings.Contains(f.Reason, tc.reason) {
						t.Errorf("%s = %v, want the %q check naming %q", what, err, checkApprovals, tc.reason)
					}
				}
				for _, id := range []string{"run-1", "check-1"} {
					if _, err := os.Lstat(layoutFor(cfg.RunsRoot, id).dir); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("a refused launch claimed %s's directory: %v", id, err)
					}
				}
				if len(l.specs) != 0 {
					t.Fatalf("a refused launch started %d processes", len(l.specs))
				}
			})
		})
	}
}

// TestApprovalsAreHeldToTheClass: only a class that takes desktop control
// runs where the launching program holds the approvals, and it needs both
// and the console; every other class is refused there whether or not the
// console is held, and runs where neither approval is.
func TestApprovalsAreHeldToTheClass(t *testing.T) {
	t.Parallel()
	all := HostFacts{ScreenRecording: true, Accessibility: true, Console: true}
	cases := map[string]struct {
		facts HostFacts
		err   error
		// desktop and other are whether a class that takes desktop control,
		// and one that doesn't, may start.
		desktop, other bool
	}{
		"approved, at the console":  {facts: all, desktop: true},
		"approved, off the console": {facts: HostFacts{ScreenRecording: true, Accessibility: true}},
		"screen recording alone":    {facts: HostFacts{ScreenRecording: true, Console: true}},
		"accessibility alone":       {facts: HostFacts{Accessibility: true, Console: true}},
		"unapproved":                {facts: HostFacts{DesktopSession: true, Console: true}, other: true},
		"unreadable":                {facts: all, err: errors.New("tccd went away")},
	}
	for name, tc := range cases {
		b := &Backend{facts: func() (HostFacts, error) { return tc.facts, tc.err }}
		for class, want := range map[domain.RunnerBackendClass]bool{
			domain.BackendUncordonedDesktopHostProcess:          tc.desktop,
			domain.BackendUncordonedSimulatorDesktopHostProcess: tc.desktop,
			domain.BackendUncordonedSimulatorHostProcess:        tc.other,
			domain.BackendCordonedHostProcess:                   tc.other,
		} {
			err := b.approvalRefusal(class)
			var f *ConformanceFailure
			if want && err != nil || !want && (!errors.As(err, &f) || f.Check != checkApprovals) {
				t.Errorf("%s: %s = %v, want allowed %t", name, class, err, want)
			}
		}
	}
}
