package cordon

import (
	"bytes"
	"errors"
	"os"
	"slices"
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
					if !errors.As(err, &f) || f.Check != CheckApprovals || !strings.Contains(f.Reason, tc.reason) {
						t.Errorf("%s = %v, want the %q check naming %q", what, err, CheckApprovals, tc.reason)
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
			if want && err != nil || !want && (!errors.As(err, &f) || f.Check != CheckApprovals) {
				t.Errorf("%s: %s = %v, want allowed %t", name, class, err, want)
			}
		}
	}
}

// TestDesktopControlLaunchesRunOnAnApprovedHostOnly: where the launching
// program holds both approvals and the console, the desktop and combined
// classes launch under their own rule files and the other two are refused;
// where it holds neither, the reverse. The combined class's run is a
// Simulator run too: its supervisor shuts down the device it left.
func TestDesktopControlLaunchesRunOnAnApprovedHostOnly(t *testing.T) {
	t.Parallel()
	const left = "00000000-0000-4000-8000-00000000000A"
	approved := HostFacts{ScreenRecording: true, Accessibility: true, DesktopSession: true, Console: true}
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		for name, facts := range map[string]HostFacts{"approved": approved, "unapproved": {DesktopSession: true, Console: true}} {
			t.Run(string(class)+" "+name, func(t *testing.T) {
				t.Parallel()
				cfg := testConfig(t)
				cordoned := cordonedRules(t, cfg)
				synctest.Test(t, func(t *testing.T) {
					f := ownedHost("another-run")
					l := &fakeLauncher{host: newFakeHost(), simulator: f, script: func(_ processSpec, p *fakeProcess) {
						f.boot(left, simulatorPrefix("run-1")+"left", 700)
						p.exit(0)
					}}
					b, err := NewForClass(cfg, class, &fakeSeeder{})
					if err != nil {
						t.Fatal(err)
					}
					useFakes(b, l)
					b.facts = func() (HostFacts, error) { return facts, nil }
					req := request("run-1")
					req.Class = class
					_, err = b.Launch(t.Context(), req)
					if class.NeedsDesktopControl() != (name == "approved") {
						var refused *ConformanceFailure
						if !errors.As(err, &refused) || refused.Check != CheckApprovals || len(l.specs) != 0 {
							t.Fatalf("Launch = %v over %d processes, want the approvals' refusal", err, len(l.specs))
						}
						return
					}
					if err != nil {
						t.Fatalf("Launch: %v", err)
					}
					rules, err := os.ReadFile(layoutFor(cfg.RunsRoot, "run-1").rules)
					if err != nil || bytes.Equal(rules, cordoned) == class.NeedsSimulator() {
						t.Errorf("read the rules it ran under: %v, or they aren't the class's", err)
					}
					devs, _ := f.devices(t.Context())
					gone := !slices.ContainsFunc(devs, func(d simDevice) bool { return d.id == left })
					if gone != class.NeedsSimulator() {
						t.Errorf("the run's device was deleted: %t", gone)
					}
				})
			})
		}
	}
}

func TestDesktopControlNeedsBothApprovalsAndTheConsole(t *testing.T) {
	t.Parallel()
	for facts, want := range map[HostFacts]bool{
		{ScreenRecording: true, Accessibility: true, Console: true}:                       true,
		{ScreenRecording: true, Accessibility: true, Console: true, DesktopSession: true}: true,
		{ScreenRecording: true, Accessibility: true, DesktopSession: true}:                false,
		{ScreenRecording: true, Console: true}:                                            false,
		{Accessibility: true, Console: true}:                                              false,
	} {
		if got := facts.DesktopControl(); got != want {
			t.Errorf("%+v: DesktopControl = %t, want %t", facts, got, want)
		}
	}
}

func TestAFullPassUsesTheDesktopOnlyForADesktopClassOrAnApprovedCordonedHost(t *testing.T) {
	t.Parallel()
	unapproved := HostFacts{DesktopSession: true, Console: true}
	for _, tc := range []struct {
		class domain.RunnerBackendClass
		facts HostFacts
		want  bool
	}{
		{domain.BackendUncordonedDesktopHostProcess, unapproved, true},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, unapproved, true},
		{domain.BackendCordonedHostProcess, HostFacts{ScreenRecording: true}, true},
		{domain.BackendCordonedHostProcess, HostFacts{Accessibility: true}, true},
		{domain.BackendCordonedHostProcess, unapproved, false},
		{domain.BackendUncordonedSimulatorHostProcess, HostFacts{ScreenRecording: true, Accessibility: true}, false},
	} {
		if got := tc.facts.PassUsesDesktop(tc.class); got != tc.want {
			t.Errorf("%s over %+v: PassUsesDesktop = %t, want %t", tc.class, tc.facts, got, tc.want)
		}
	}
}
