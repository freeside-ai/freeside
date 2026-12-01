//go:build darwin && cgo

package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestApprovedLaunchersFullPassInARealLaunch runs the cordoned class's whole
// suite, over a launcher that holds both approvals, through real launches:
// the disclaimed start, the rules that keep the launcher's program from a run,
// and every route. The desktop is a file, so nothing is captured or posted.
func TestApprovedLaunchersFullPassInARealLaunch(t *testing.T) {
	t.Parallel()
	requireNestedSandbox(t)
	for name, tc := range map[string]struct {
		window uint32
		// outer changes what the launcher's own routes do.
		outer landingReach
		// facts is what the host reads as, and with late, only once the
		// stand-in is up.
		facts HostFacts
		late  bool
		check string
		// cut cancels the pass during the launcher's own press.
		cut bool
	}{
		"kept": {window: standWindow, facts: approvedHost},
		"input that landed although the probe said it was refused": {
			window: leakyWindow, facts: approvedHost, check: checkReach,
		},
		"a control that doesn't land": {
			window: standWindow, outer: landingReach{dead: []reachRoute{routeScreencapture}}, facts: approvedHost, check: checkReach,
		},
		"no console": {
			window: standWindow, facts: HostFacts{ScreenRecording: true, Accessibility: true, DesktopSession: true}, check: CheckDesktop,
		},
		"an approval gone": {
			window: standWindow, facts: HostFacts{ScreenRecording: true, DesktopSession: true, Console: true}, check: CheckApprovals,
		},
		"the console gone by the end": {
			window: standWindow, facts: HostFacts{ScreenRecording: true, Accessibility: true, DesktopSession: true}, late: true, check: CheckDesktop,
		},
		"cut short": {window: standWindow, facts: approvedHost, cut: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := suiteFixture(t)
			b := approvedBackend(t, cfg, moduleSeeder{}, approvedHost)
			rec := &fakeRecorder{}
			s := testSuite(t, b, WithConformanceRecorder(rec))
			window := &fileWindow{id: tc.window}
			b.facts = func() (HostFacts, error) {
				if tc.late && window.starts == 0 {
					return approvedHost, nil
				}
				return tc.facts, nil
			}
			s.outside, s.windows = &fakeOutside{}, window
			s.reach, s.routes = &tc.outer, fakeLauncherRoutes(&tc.outer)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cut {
				tc.outer.also = func(route reachRoute, _ reachTarget) {
					if route == routePress {
						cancel()
					}
				}
			}
			err := s.Full(ctx)
			var f *ConformanceFailure
			if tc.cut {
				if !errors.Is(err, context.Canceled) || errors.As(err, &f) || declares(b) ||
					!slices.Equal(rec.recorded(), []domain.ConformanceOutcome{domain.ConformanceSuperseded}) {
					t.Fatalf("Full = %v, recorded %v, declared %t", err, rec.recorded(), declares(b))
				}
				return
			}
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
			facts, err := b.HostFacts()
			if err != nil || declares(b) != (tc.check == "") || facts.Covered != (tc.check == "") {
				t.Fatalf("declared %t, facts %+v, %v", declares(b), facts, err)
			}
			if tc.check != "" {
				return
			}
			// The pre-job probe re-proves what takes no screen and no input.
			if err := s.ProbeBeforeJob(t.Context()); err != nil || window.starts != 1 || !declares(b) {
				t.Fatalf("ProbeBeforeJob = %v, with %d windows, declared %t", err, window.starts, declares(b))
			}
		})
	}
}

// fakeRoutes is a probe in a fakeLauncher that tries what it's asked to over a
// desktop that refuses it. at runs after each route is tried, with its
// directory, and after the last one with no route.
func fakeRoutes(at func(route reachRoute, log, ctl string)) func(processSpec, *fakeProcess) {
	return func(spec processSpec, p *fakeProcess) {
		dir, ctl := specOf(spec).Reach.Dir, filepath.Join(filepath.Dir(spec.dir), "ctl")
		for n := 0; ; n++ {
			ctx, cancel := context.WithTimeout(context.Background(), reachStepTimeout)
			var step reachStep
			err := awaitReach(ctx, reachAsk(dir, n), &step)
			cancel()
			if err != nil {
				p.exit(1)
				return
			}
			result := attemptReach(&landingReach{refuse: true}, step.Route, step.Target)
			at(step.Route, step.Target.Log, ctl)
			if step.Done {
				passingProbe(spec, p)
				return
			}
			_ = writeReach(reachDid(dir, n), result)
		}
	}
}

// goneWindow is a stand-in that can't start because its program was removed.
type goneWindow struct{ remove func() }

func (w goneWindow) start(string, string) (*desktopWindow, error) {
	w.remove()
	return nil, errors.New("fork/exec: no such file or directory")
}

// TestAnApprovedPassThatWasntFinished runs a covered host's full pass over
// fakes. One that was cut short, or whose launcher's binary was removed,
// leaves its marker newest and declares nothing, and what the launch did
// before that records a failure all the same.
func TestAnApprovedPassThatWasntFinished(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		at func(cut, remove func()) func(route reachRoute, log, ctl string)
		// window and routes have the pass's own start of either fail, its
		// program removed or its context ended.
		window, routes, cutRoutes bool
		breach                    bool
		is                        error
	}{
		"cut short": {
			at: func(cut, _ func()) func(reachRoute, string, string) {
				return func(reachRoute, string, string) { cut() }
			},
			is: context.Canceled,
		},
		"cut short once input had reached the stand-in": {
			at: func(cut, _ func()) func(reachRoute, string, string) {
				return func(_ reachRoute, log, _ string) { _ = logLines(log, standInMouse); cut() }
			},
			breach: true,
		},
		"removed while the probe ran": {
			at: func(_, remove func()) func(reachRoute, string, string) {
				return func(route reachRoute, _, _ string) {
					if route == "" {
						remove()
					}
				}
			},
			is: ErrBinaryReplaced,
		},
		"removed while the probe ran, which opened an app": {
			at: func(_, remove func()) func(reachRoute, string, string) {
				return func(route reachRoute, _, ctl string) {
					if route == "" {
						_ = os.WriteFile(filepath.Join(ctl, "opened"), nil, 0o600)
						remove()
					}
				}
			},
			breach: true,
		},
		"removed before the stand-in starts":  {window: true, is: ErrBinaryReplaced},
		"removed before the routes start":     {routes: true, is: ErrBinaryReplaced},
		"cut short before the routes started": {cutRoutes: true, is: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cut := context.WithCancel(t.Context())
			defer cut()
			l := &fakeLauncher{host: newFakeHost(), obeyTerm: true}
			b, s, rec, _ := fakedFull(t, l)
			a := approvedBackend(t, b.cfg, &fakeSeeder{}, approvedHost)
			b.held, b.facts, b.rules = a.held, a.facts, a.rules
			b.launcher, b.daemonPath = a.launcher, a.daemonPath
			declared(t, b)
			remove := func() { _ = os.Remove(b.launcher) }
			if tc.at != nil {
				l.script = fakeRoutes(tc.at(cut, remove))
			}
			outer := &landingReach{}
			s.reach, s.routes, s.windows = outer, fakeLauncherRoutes(outer), &fileWindow{id: standWindow}
			if tc.window {
				s.windows = goneWindow{remove}
			}
			if tc.routes || tc.cutRoutes {
				s.routes = func(context.Context, string, string) (func(), error) {
					if tc.routes {
						remove()
					} else {
						cut()
					}
					return nil, errors.New("fork/exec")
				}
			}
			err := s.Full(ctx)
			want := []domain.ConformanceOutcome{domain.ConformanceSuperseded}
			if tc.breach {
				want = append(want, domain.ConformanceFailed)
			}
			var f *ConformanceFailure
			if errors.As(err, &f) != tc.breach || tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("Full = %v", err)
			}
			if got := rec.recorded(); !slices.Equal(got, want) || declares(b) {
				t.Fatalf("recorded %v, want %v, declared %t after %v", got, want, declares(b), err)
			}
		})
	}
}

// TestRulesKeepARunFromTheLauncher runs commands under a held backend's rule
// file, outside a launch, and shows none can start the launcher's program or
// put it under another name, by any name it has.
func TestRulesKeepARunFromTheLauncher(t *testing.T) {
	t.Parallel()
	requireNestedSandbox(t)
	cfg := newHostFixture(t).cfg
	b := approvedBackend(t, cfg, &fakeSeeder{}, approvedHost)
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules.sb")
	if err := os.WriteFile(rules, b.rules, 0o600); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain.sb")
	if err := os.WriteFile(plain, cordonedRules(t, cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(b.launcher)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat")
	}
	// What the rules would stop a run from writing to is of no interest here,
	// so each command's copy goes to the run's own directory.
	run := filepath.Join(cfg.RunsRoot, "run")
	runCommand := func(ruleFile string, argv []string) error {
		if err := os.RemoveAll(run); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(run, 0o700); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(run, "script")
		if err := os.WriteFile(script, []byte("#!"+b.launcher+" cordon probe\n"), 0o700); err != nil { //nolint:gosec // G306: the kernel runs it
			t.Fatal(err)
		}
		args := append([]string{"-f", ruleFile}, sandboxParams(cfg, run, filepath.Join(dir, "tag"))...)
		out, err := exec.Command(sandboxExec, append(args, argv...)...).CombinedOutput() //nolint:gosec // G204: this test's own commands
		// The program's own complaint means that it started.
		if strings.Contains(string(out), "usage: freesided cordon") {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	copied := filepath.Join(run, "copied")
	commands := map[string][]string{
		"start":                           {b.launcher, "cordon", "disclaim"},
		"start by the data volume's path": {"/System/Volumes/Data" + b.launcher, "cordon", "disclaim"},
		"start by its file number":        {fmt.Sprintf("/.vol/%d/%d", stat.Dev, stat.Ino), "cordon", "disclaim"},
		"start in another case":           {filepath.Join(filepath.Dir(b.launcher), strings.ToUpper(filepath.Base(b.launcher))), "cordon", "disclaim"},
		"start as an interpreter":         {filepath.Join(run, "script")},
		"start from a shell":              {"/bin/sh", "-c", `exec "$0" cordon disclaim`, b.launcher},
		"read":                            {"/usr/bin/head", "-c", "1", b.launcher},
		"copy":                            {"/bin/cp", b.launcher, copied},
		"clone":                           {"/bin/cp", "-c", b.launcher, copied},
		"link":                            {"/bin/ln", b.launcher, copied},
		"rename":                          {"/bin/mv", b.launcher, copied},
		"rename its directory":            {"/bin/mv", filepath.Dir(b.launcher), copied},
		"replace":                         {"/bin/cp", "-f", "/usr/bin/true", b.launcher},
		"remove":                          {"/bin/rm", "-f", b.launcher},
		"touch":                           {"/usr/bin/touch", b.launcher},
	}
	// A command that isn't stopped proves something only where it works
	// without the launcher's rules. The ones that would take the launcher
	// away have no control.
	for name, argv := range commands {
		err := runCommand(rules, argv)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "not permitted") {
			t.Errorf("%s: %v, want it refused", name, err)
		}
		if digest, err := fileSHA256(b.launcher); err != nil || digest != b.daemonDigest {
			t.Fatalf("%s: the launcher changed: %v", name, err)
		}
		if err := soleLink(b.launcher); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, name := range []string{
		"start", "start by the data volume's path", "start by its file number", "start in another case",
		"start as an interpreter", "start from a shell", "read", "copy", "clone",
	} {
		if err := runCommand(plain, commands[name]); err != nil {
			t.Errorf("control: %s without the launcher's rules: %v", name, err)
		}
	}
}
