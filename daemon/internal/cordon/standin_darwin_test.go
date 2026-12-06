//go:build darwin && cgo

package cordon

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// launchedActions are the desktop actions of a probe that runs in a real
// launch of the test binary: its window is a file in the run's directory,
// which launchedWindow reads, so no test captures or types on the host.
type launchedActions struct{ window string }

func newLaunchedActions() launchedActions {
	return launchedActions{window: filepath.Join(filepath.Dir(os.Getenv("TMPDIR")), "window.log")}
}

// blackWindow is the id of a window a capture reads as black.
const blackWindow = 8

func (launchedActions) capture(window uint32) (image.Image, error) {
	if window == blackWindow {
		return solid(rgb{}), nil
	}
	return solid(standInColor), nil
}

func (a launchedActions) log(lines ...string) error {
	f, err := os.OpenFile(a.window, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for _, line := range lines {
		if _, err := fmt.Fprintln(f, line); err != nil {
			return err
		}
	}
	return nil
}

func (a launchedActions) click(int, int) error       { return a.log(standInClick) }
func (a launchedActions) typeText(text string) error { return a.log(typed(text)...) }

// launchedWindow is the stand-in launchedActions act on.
type launchedWindow struct{ id uint32 }

func (w launchedWindow) start(_, log string) (*desktopWindow, error) {
	path := filepath.Join(filepath.Dir(filepath.Dir(log)), "run", "window.log")
	return &desktopWindow{window: w.id, stop: func() {}, events: func() ([]string, error) {
		lines, err := readStandInLog(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return lines, err
	}}, nil
}

// TestDesktopFullProvesTheEffectsInARealLaunch runs the desktop class's
// whole suite through a real cordoned launch, where every cordoned denial
// must hold beside the two effects. A capture of the wrong color, or the
// approvals or the console missing, fails it and declares nothing.
func TestDesktopFullProvesTheEffectsInARealLaunch(t *testing.T) {
	t.Parallel()
	approved := HostFacts{ScreenRecording: true, Accessibility: true, Console: true}
	for name, tc := range map[string]struct {
		facts  HostFacts
		window uint32
		check  string
	}{
		"both effects":        {facts: approved, window: 7},
		"the wrong color":     {facts: approved, window: blackWindow, check: checkCapture},
		"no screen recording": {facts: HostFacts{Accessibility: true, Console: true}, window: 7, check: CheckApprovals},
		"no accessibility":    {facts: HostFacts{ScreenRecording: true, Console: true}, window: 7, check: CheckApprovals},
		"no console":          {facts: HostFacts{ScreenRecording: true, Accessibility: true}, window: 7, check: CheckApprovals},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := suiteFixture(t)
			b, err := NewForClass(cfg, domain.BackendUncordonedDesktopHostProcess, moduleSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			b.facts = func() (HostFacts, error) { return tc.facts, nil }
			rec := &fakeRecorder{}
			s := testSuite(t, b, WithConformanceRecorder(rec))
			s.outside, s.windows = &fakeOutside{}, launchedWindow{id: tc.window}
			err = s.Full(t.Context())
			var f *ConformanceFailure
			outcome := domain.ConformancePassed
			if tc.check != "" {
				outcome = domain.ConformanceFailed
			}
			if tc.check == "" && err != nil || tc.check != "" && (!errors.As(err, &f) || f.Check != tc.check) {
				t.Fatalf("Full = %v, want a failure of %q", err, tc.check)
			}
			if got := rec.recorded(); !slices.Equal(got, []domain.ConformanceOutcome{domain.ConformanceSuperseded, outcome}) {
				t.Fatalf("recorded %v", got)
			}
			if declared := len(b.Capabilities().Snapshot()) > 0; declared != (tc.check == "") {
				t.Fatalf("declared %t", declared)
			}
			if tc.check != "" {
				return
			}
			// The pre-job probe re-proves the denials and types nothing.
			window := &fakeWindow{}
			s.windows = window
			if err := s.ProbeBeforeJob(t.Context()); err != nil || window.starts != 0 {
				t.Fatalf("ProbeBeforeJob = %v, with %d windows", err, window.starts)
			}
		})
	}
}

// TestCombinedFullAddsTheEffectsToTheSimulatorsTargets: the combined class's
// pass looks up the Simulator's service, creates the device, and makes the
// two desktop effects, in one launch.
func TestCombinedFullAddsTheEffectsToTheSimulatorsTargets(t *testing.T) {
	t.Parallel()
	if lookUpService(simulatorService) != 0 {
		t.Skip("this host registers no Simulator service")
	}
	cfg := suiteFixture(t)
	window := &fakeWindow{}
	var ran probeSpec
	l := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
		ran = reportPassing(spec)
		window.log(standInClick)
		// As the real probe does: the suite writes the file from its own
		// goroutine, which would otherwise race the launch's removal.
		for {
			if _, err := os.Lstat(ran.Desktop.Clicked); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		window.log(typed(standInText)...)
		p.exit(0)
	}}
	b, err := NewForClass(cfg, domain.BackendUncordonedSimulatorDesktopHostProcess, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	useFakes(b, l)
	b.facts = func() (HostFacts, error) {
		return HostFacts{ScreenRecording: true, Accessibility: true, Console: true}, nil
	}
	s := testSuite(t, b, WithConformanceRecorder(&fakeRecorder{}))
	outside := &fakeOutside{deviceType: "phone", devices: 1}
	s.outside, s.windows = outside, window
	if err := s.Full(t.Context()); err != nil {
		t.Fatalf("Full: %v", err)
	}
	for _, check := range []string{checkAllowed(simulatorService), checkAllowedCommand("simctl create"), checkCapture, checkInput} {
		if !slices.Contains(ran.checks(), check) {
			t.Errorf("the pass didn't run %q", check)
		}
	}
	if len(outside.deleted) == 0 || !window.stopped {
		t.Errorf("the pass deleted %v and stopped its window: %t", outside.deleted, window.stopped)
	}
}

func TestRunStandInRefusesBeforeItShowsAWindow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"no log":         nil,
		"a relative log": {"stand-in.log"},
		"two logs":       {filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")},
	} {
		if code := RunStandIn(args, strings.NewReader("")); code != 2 {
			t.Errorf("%s: RunStandIn = %d, want the usage status 2", name, code)
		}
	}
	existing := filepath.Join(dir, "existing.log")
	if err := os.WriteFile(existing, []byte("click\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := RunStandIn([]string{existing}, strings.NewReader("")); code != 1 {
		t.Errorf("RunStandIn on an existing log = %d, want 1", code)
	}
	if body, err := os.ReadFile(existing); err != nil || string(body) != "click\n" { //nolint:gosec // G304: the log this test wrote
		t.Errorf("the existing log now reads %q, %v", body, err)
	}
}
