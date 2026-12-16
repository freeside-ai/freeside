package cordon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var approvedHost = HostFacts{ScreenRecording: true, Accessibility: true, DesktopSession: true, Console: true}

func approvedBackend(t *testing.T, cfg Config, seeder Seeder, facts HostFacts) *Backend {
	t.Helper()
	b, err := newBackend(cfg, domain.BackendCordonedHostProcess, seeder,
		func() (HostFacts, error) { return facts, nil }, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "launcher")
	if err := stageProbe(b.daemonPath, b.daemonDigest, launcher); err != nil {
		t.Fatal(err)
	}
	b.daemonPath, b.launcher = launcher, launcher
	if b.rules, err = renderRules(cfg, b.class, launcher); err != nil {
		t.Fatal(err)
	}
	return b
}

func declare(t *testing.T, b *Backend) {
	t.Helper()
	generation, err := b.beginConformanceProof(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.concludeConformanceProof(generation, true, nil); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalsAreKeptOnlyWhereTheyCanBe(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	build := func(class domain.RunnerBackendClass, facts HostFacts, err error, charged bool) *Backend {
		b, newErr := newBackend(cfg, class, &fakeSeeder{},
			func() (HostFacts, error) { return facts, err }, func() bool { return charged })
		if newErr != nil {
			t.Fatal(newErr)
		}
		return b
	}
	for _, tc := range []struct {
		name    string
		class   domain.RunnerBackendClass
		facts   HostFacts
		err     error
		charged bool
		kept    bool
	}{
		{name: "both", class: domain.BackendCordonedHostProcess, facts: approvedHost, charged: true, kept: true},
		{name: "screen recording", class: domain.BackendCordonedHostProcess, facts: HostFacts{ScreenRecording: true}, charged: true, kept: true},
		{name: "accessibility", class: domain.BackendCordonedHostProcess, facts: HostFacts{Accessibility: true}, charged: true, kept: true},
		{name: "none", class: domain.BackendCordonedHostProcess, facts: HostFacts{Console: true}, charged: true},
		{name: "charged to another", class: domain.BackendCordonedHostProcess, facts: approvedHost},
		{name: "unreadable", class: domain.BackendCordonedHostProcess, facts: approvedHost, err: errors.New("tccd went away"), charged: true},
		{name: "Simulator", class: domain.BackendUncordonedSimulatorHostProcess, facts: approvedHost, charged: true},
		{name: "desktop", class: domain.BackendUncordonedDesktopHostProcess, facts: approvedHost, charged: true},
		{name: "combined", class: domain.BackendUncordonedSimulatorDesktopHostProcess, facts: approvedHost, charged: true},
	} {
		plain := build(tc.class, HostFacts{}, nil, true)
		got := build(tc.class, tc.facts, tc.err, tc.charged)
		same := got.ConfigurationDigest() == plain.ConfigurationDigest() && string(got.rules) == string(plain.rules)
		if (got.held != nil) != tc.kept || same == tc.kept {
			t.Errorf("%s: held %+v, unchanged %t; want kept %t", tc.name, got.held, same, tc.kept)
		}
		if tc.kept && strings.Count(string(got.rules), "(literal "+sbString(got.launcher)+")") != 1 {
			t.Errorf("%s: the rules don't deny %s once", tc.name, got.launcher)
		}
		argv, confined := got.programArgv(layoutFor(cfg.RunsRoot, "run"), "make"), confinedArgv(cfg, layoutFor(cfg.RunsRoot, "run"), "make")
		if tc.kept {
			confined = slices.Concat([]string{got.daemonPath, "cordon", "disclaim"}, confined)
		}
		if !slices.Equal(argv, confined) {
			t.Errorf("%s: a program starts as %q, want %q", tc.name, argv, confined)
		}
	}
	both := build(domain.BackendCordonedHostProcess, approvedHost, nil, true)
	one := build(domain.BackendCordonedHostProcess, HostFacts{ScreenRecording: true}, nil, true)
	if both.ConfigurationDigest() == one.ConfigurationDigest() {
		t.Error("one approval and both share a configuration digest")
	}
}

func TestNoApprovalsAreKeptForABundledProgram(t *testing.T) {
	t.Parallel()
	for path, kept := range map[string]bool{
		"/usr/local/libexec/freesided":                                    true,
		"/opt/my.apps/freesided":                                          true,
		"/Applications/Freeside.app/Contents/Resources/freesided":         false,
		"/Applications/Freeside.APP/freesided":                            false,
		"/opt/renamed/contents/MacOS/freesided":                           false,
		"/opt/Freeside.framework/Versions/A/freesided":                    false,
		"/opt/Freeside.xpc/freesided":                                     false,
		"/Applications/Freeside.app/Contents/Library/Helpers/x/freesided": false,
	} {
		held := approvalsToKeep(domain.BackendCordonedHostProcess, path,
			func() (HostFacts, error) { return approvedHost, nil }, func() bool { return true })
		if (held != nil) != kept {
			t.Errorf("%s: held %+v, want kept %t", path, held, kept)
		}
	}
}

func TestCoveredLaunchesRun(t *testing.T) {
	t.Parallel()
	changed := HostFacts{ScreenRecording: true, Console: true}
	for name, tc := range map[string]struct {
		facts      HostFacts
		undeclared bool
		linked     bool
		check      string
		pass       string
	}{
		"covered":                      {facts: approvedHost},
		"covered, off the console":     {facts: HostFacts{ScreenRecording: true, Accessibility: true}},
		"no pass":                      {facts: approvedHost, undeclared: true, check: CheckApprovals},
		"an approval was taken":        {facts: changed, check: CheckApprovals, pass: CheckApprovals},
		"the program has another name": {facts: approvedHost, linked: true, check: CheckApprovals, pass: CheckLauncherProgram},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			synctest.Test(t, func(t *testing.T) {
				b := approvedBackend(t, cfg, &fakeSeeder{}, approvedHost)
				l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
				useFakes(b, l)
				b.facts = func() (HostFacts, error) { return tc.facts, nil }
				if !tc.undeclared {
					declare(t, b)
				}
				if tc.linked {
					if err := os.Link(b.launcher, b.launcher+"-again"); err != nil {
						t.Fatal(err)
					}
				}
				refusedBy := func(what string, err error, check string) {
					t.Helper()
					var f *ConformanceFailure
					if (check == "") != (err == nil) || check != "" && (!errors.As(err, &f) || f.Check != check) {
						t.Errorf("%s = %v, want the %q check", what, err, check)
					}
				}
				refusedBy("preconditions", testSuite(t, b).preconditions(t.Context(), false), tc.pass)
				facts, err := b.HostFacts()
				if err != nil || facts.Covered != (tc.check == "") {
					t.Errorf("HostFacts = %+v, %v", facts, err)
				}
				refusedBy("a hello's answer", facts.Refusal(b.class), tc.check)
				_, err = b.Launch(t.Context(), request("run-1"))
				refusedBy("Launch", err, tc.check)
				_, err = b.Check(t.Context(), checkRequest("check-1"))
				refusedBy("Check", err, tc.check)
				if tc.check != "" {
					if len(l.specs) != 0 {
						t.Errorf("a refused launch started %d processes", len(l.specs))
					}
					return
				}
				for i, id := range []string{"run-1", "check-1"} {
					run := layoutFor(cfg.RunsRoot, id)
					if got := l.specs[2*i+1].argv[:4]; !slices.Equal(got, []string{b.daemonPath, "cordon", "disclaim", sandboxExec}) {
						t.Errorf("%s's program starts as %q", id, got)
					}
					copied := filepath.Join(run.tools, "freesided")
					shim, err := os.ReadFile(filepath.Join(run.tools, "freeside-commit-plan"))
					if err != nil || !strings.Contains(string(shim), copied) {
						t.Errorf("%s's commit-plan command: %v: %s", id, err, shim)
					}
					if digest, err := fileSHA256(copied); err != nil || digest != b.daemonDigest {
						t.Errorf("%s's copy of the program: %s, %v", id, digest, err)
					}
				}
			})
		})
	}
}

type withdrawingSeeder struct {
	fakeSeeder
	take func()
}

func (s *withdrawingSeeder) FetchBaseWorktree(ctx context.Context, repo, ref, sha, dir string) error {
	s.take()
	return s.fakeSeeder.FetchBaseWorktree(ctx, repo, ref, sha, dir)
}

func TestALaunchIsHeldToTheApprovalsWhenItStarts(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	synctest.Test(t, func(t *testing.T) {
		seeder := &withdrawingSeeder{}
		b := approvedBackend(t, cfg, seeder, approvedHost)
		seeder.take = func() {
			if err := b.withdrawConformance(nil); err != nil {
				t.Error(err)
			}
		}
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		useFakes(b, l)
		b.facts = func() (HostFacts, error) { return approvedHost, nil }
		declare(t, b)
		_, launchErr := b.Launch(t.Context(), request("run-1"))
		declare(t, b)
		_, checkErr := b.Check(t.Context(), checkRequest("check-1"))
		for what, err := range map[string]error{"Launch": launchErr, "Check": checkErr} {
			var f *ConformanceFailure
			if !errors.As(err, &f) || f.Check != CheckApprovals {
				t.Errorf("%s = %v, want the approvals' refusal", what, err)
			}
		}
		if len(l.specs) != 0 {
			t.Errorf("a refused launch started %d processes", len(l.specs))
		}
	})
}

func TestAMissingLauncherBinaryCountsAsReplaced(t *testing.T) {
	t.Parallel()
	b := approvedBackend(t, testConfig(t), &fakeSeeder{}, approvedHost)
	if err := b.passRefusal(); err != nil {
		t.Fatalf("passRefusal = %v", err)
	}
	if err := os.Remove(b.launcher); err != nil {
		t.Fatal(err)
	}
	if _, err := testSuite(t, b).readTargets(); !errors.Is(err, ErrBinaryReplaced) {
		t.Fatalf("readTargets = %v, want ErrBinaryReplaced", err)
	}
	err := b.passRefusal()
	if !errors.Is(err, ErrBinaryReplaced) || !endedUntested(t.Context(), err) {
		t.Fatalf("passRefusal = %v, want ErrBinaryReplaced", err)
	}
}

func TestCoverageIsTheCordonedClasssAlone(t *testing.T) {
	t.Parallel()
	covered := HostFacts{ScreenRecording: true, Accessibility: true, Covered: true}
	for class, want := range map[domain.RunnerBackendClass]bool{
		domain.BackendCordonedHostProcess:                   true,
		domain.BackendUncordonedSimulatorHostProcess:        false,
		domain.BackendUncordonedDesktopHostProcess:          false,
		domain.BackendUncordonedSimulatorDesktopHostProcess: false,
	} {
		if err := covered.Refusal(class); (err == nil) != want {
			t.Errorf("%s = %v, want allowed %t", class, err, want)
		}
	}
}

func TestApprovalChecksAskAboutTheLauncherOnlyWhereItsApprovalsAreKept(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	l := layoutFor(cfg.RunsRoot, "probe-run")
	probe := filepath.Join(l.runRoot, probeExecutable)
	plain, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	var unkept probeSpec
	plain.addApprovalChecks(&unkept, l)
	if unkept.Unapproved || unkept.Program != nil || len(unkept.AllowedCommands) != 0 {
		t.Errorf("a backend that keeps no approvals asked %+v", unkept)
	}
	b := approvedBackend(t, cfg, &fakeSeeder{}, approvedHost)
	allowed := probeCommand{Name: "already allowed", Argv: []string{"/usr/bin/true"}}
	kept := probeSpec{AllowedCommands: []probeCommand{allowed}}
	b.addApprovalChecks(&kept, l)
	if !kept.Unapproved {
		t.Error("the probe isn't asked whether it holds an approval")
	}
	if kept.Program == nil || kept.Program.Path != b.launcher || filepath.Dir(kept.Program.Link) != l.runRoot {
		t.Errorf("the probe tries to start and link %+v, want the launcher %s linked inside %s", kept.Program, b.launcher, l.runRoot)
	}
	unapproved := slices.Concat([]string{probe, "cordon", "disclaim", probe}, probeVerb, []string{probeSpec{Unapproved: true}.arg()})
	got := kept.AllowedCommands
	if len(got) != 2 || got[0].Name != allowed.Name || got[1].Name != checkUnapproved || !slices.Equal(got[1].Argv, unapproved) {
		t.Errorf("allowed commands = %+v, want %q then %q started disclaimed as %q", got, allowed.Name, checkUnapproved, unapproved)
	}
}
