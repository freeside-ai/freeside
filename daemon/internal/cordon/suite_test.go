package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func init() {
	hostFactsReader = func() (HostFacts, error) { return HostFacts{}, nil }
}

type fakeRecorder struct {
	mu       sync.Mutex
	outcomes []domain.ConformanceOutcome
	fail     error
}

func (r *fakeRecorder) RecordBackendConformance(_ context.Context, record domain.BackendConformance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	r.outcomes = append(r.outcomes, record.Outcome)
	return nil
}

func (r *fakeRecorder) recorded() []domain.ConformanceOutcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.outcomes)
}

func pinnedCLI(t *testing.T, cfg *Config) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(cfg.AgentCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.AgentCLI, []byte("the agent CLI"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(cfg.AgentCLI)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AgentCLISHA256 = digest
}

type fakeOutside struct {
	mu         sync.Mutex
	started    []string
	stopped    []string
	kicked     int
	stuck      bool
	env        map[string]string
	setEnvs    []string
	unsetEnvs  []string
	devices    int
	deviceType string
	deleted    []string
	deleteErr  error
	before     func(call string)
	fail       error
	answered   func()
}

func (o *fakeOutside) call(ctx context.Context, name string) error {
	if o.before != nil {
		o.before(name)
	}
	if o.fail != nil {
		return o.fail
	}
	return ctx.Err()
}

func (*fakeOutside) guiDomain() string { return "gui/501" }

func (o *fakeOutside) startJob(ctx context.Context, plist string) error {
	if err := o.call(ctx, "startJob"); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started = append(o.started, strings.TrimSuffix(filepath.Base(plist), ".plist"))
	return nil
}

func (o *fakeOutside) job(ctx context.Context, target string) (int, bool, error) {
	if err := o.call(ctx, "job"); err != nil {
		return 0, false, err
	}
	if err := ownTarget(target); err != nil {
		return 0, false, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.answered != nil {
		defer o.answered()
	}
	if slices.Contains(o.started, filepath.Base(target)) && !slices.Contains(o.stopped, target) {
		return 4242 + o.kicked, true, nil
	}
	return 0, false, nil
}

func (o *fakeOutside) kickstartJob(ctx context.Context, target string) error {
	if err := o.call(ctx, "kickstartJob"); err != nil {
		return err
	}
	if err := ownTarget(target); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stuck {
		o.kicked++
	}
	return nil
}

func (o *fakeOutside) stopJob(_ context.Context, target string) error {
	if err := ownTarget(target); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stopped = append(o.stopped, target)
	return nil
}

func (o *fakeOutside) getEnv(ctx context.Context, name string) (string, error) {
	if err := o.call(ctx, "getEnv"); err != nil {
		return "", err
	}
	if err := ownEnvVar(name); err != nil {
		return "", err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.answered != nil {
		defer o.answered()
	}
	return o.env[name], nil
}

func (o *fakeOutside) setEnv(ctx context.Context, name, value string) error {
	if err := o.call(ctx, "setEnv"); err != nil {
		return err
	}
	if err := ownEnvVar(name); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.env == nil {
		o.env = map[string]string{}
	}
	o.env[name] = value
	o.setEnvs = append(o.setEnvs, name)
	return nil
}

func (o *fakeOutside) unsetEnv(_ context.Context, name string) error {
	if err := ownEnvVar(name); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.env, name)
	o.unsetEnvs = append(o.unsetEnvs, name)
	return nil
}

func (o *fakeOutside) simDeviceType(ctx context.Context) (string, error) {
	return o.deviceType, o.call(ctx, "simDeviceType")
}

func (o *fakeOutside) simDevices(ctx context.Context, _ string) (int, error) {
	return o.devices, o.call(ctx, "simDevices")
}

func (o *fakeOutside) simDelete(ctx context.Context, name string) error {
	if err := o.call(ctx, "simDelete"); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deleted = append(o.deleted, name)
	return o.deleteErr
}

func testSuite(t *testing.T, b *Backend, opts ...SuiteOption) *Suite {
	t.Helper()
	s, err := NewSuite(b, opts...)
	if err != nil {
		t.Fatal(err)
	}
	s.outside = &fakeOutside{}
	s.environ = func() []string { return []string{"PATH=/usr/bin:/bin", "HOME=/Users/owner"} }
	s.args = []string{"freesided", "prod"}
	s.managedSettings = filepath.Join(t.TempDir(), "managed-settings.json")
	s.reach = &landingReach{}
	s.routes = fakeLauncherRoutes(s.reach)
	return s
}

func TestPreconditionsRefuse(t *testing.T) {
	t.Parallel()
	const token = "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyzAB"
	cases := map[string]struct {
		change    func(t *testing.T, s *Suite)
		wantCheck string
	}{
		"a secret-named variable": {
			change:    func(_ *testing.T, s *Suite) { s.environ = func() []string { return []string{"GH_TOKEN=" + token} } },
			wantCheck: "daemon environment",
		},
		"a credential under another name": {
			change:    func(_ *testing.T, s *Suite) { s.environ = func() []string { return []string{"NOTE=" + token} } },
			wantCheck: "daemon environment",
		},
		"a secret-named argument": {
			change:    func(_ *testing.T, s *Suite) { s.args = []string{"freesided", "-api-key=k3y"} },
			wantCheck: "daemon arguments",
		},
		"a credential argument": {
			change:    func(_ *testing.T, s *Suite) { s.args = []string{"freesided", "-token", token} },
			wantCheck: "daemon arguments",
		},
		"managed settings that set the sandbox": {
			change: func(t *testing.T, s *Suite) {
				if err := os.WriteFile(s.managedSettings, []byte(`{"sandbox":{"enabled":true}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCheck: "agent CLI sandbox",
		},
		"unreadable managed settings": {
			change: func(t *testing.T, s *Suite) {
				if err := os.WriteFile(s.managedSettings, []byte(`{`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCheck: "agent CLI sandbox",
		},
		"a CLI off its pin": {
			change: func(t *testing.T, s *Suite) {
				if err := os.WriteFile(s.b.cfg.AgentCLI, []byte("another build"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCheck: "agent CLI pin",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			b, err := New(cfg, &fakeSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			s := testSuite(t, b)
			if err := s.preconditions(t.Context(), false); err != nil {
				t.Fatalf("clean preconditions: %v", err)
			}
			c.change(t, s)
			err = s.preconditions(t.Context(), false)
			var f *ConformanceFailure
			if !errors.As(err, &f) || f.Check != c.wantCheck {
				t.Fatalf("preconditions = %v, want a %q failure", err, c.wantCheck)
			}
			if strings.Contains(err.Error(), token) {
				t.Fatalf("the failure prints the credential: %v", err)
			}
		})
	}
}

func TestPreconditionsAcceptWhereACredentialLives(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b)
	s.args = []string{"freesided", "prod", "-publication-credentials-dir=/var/freeside/app", "-rig-token-file=/var/freeside/rig"}
	s.environ = func() []string { return []string{"PATH=/usr/bin:/bin", "FREESIDE_TOKEN_FILE=/var/freeside/token"} }
	if err := s.preconditions(t.Context(), false); err != nil {
		t.Fatalf("preconditions = %v, want a path accepted", err)
	}
}

func TestEnvironmentFailureNamesOnlyTheVariable(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b)
	s.environ = func() []string { return []string{"ANTHROPIC_API_KEY=sk-not-printed", "PATH=/bin"} }
	err = s.preconditions(t.Context(), false)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") || strings.Contains(err.Error(), "sk-not-printed") {
		t.Fatalf("preconditions = %v", err)
	}
}

func TestFullRefusesACodexCLIThatIsNotItsPin(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	cfg.CodexCLI = filepath.Join(filepath.Dir(cfg.AgentCLI), "codex")
	if err := os.WriteFile(cfg.CodexCLI, []byte("the Codex CLI"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.CodexCLISHA256 = strings.Repeat("0", 64)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b, WithConformanceRecorder(&fakeRecorder{}))
	var f *ConformanceFailure
	if err := s.Full(t.Context()); !errors.As(err, &f) || f.Check != "Codex CLI pin" {
		t.Fatalf("Full = %v, want the Codex CLI pin unproven", err)
	}
	if declares(b) {
		t.Fatal("a Codex CLI off its pin left the declaration standing")
	}
}

func TestFullRecordsAFailedPassAndDeclaresNothing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	cfg.AgentCLISHA256 = strings.Repeat("0", 64)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	rec := &fakeRecorder{}
	s := testSuite(t, b, WithConformanceRecorder(rec))
	err = s.Full(t.Context())
	var f *ConformanceFailure
	if !errors.As(err, &f) || f.Check != "agent CLI pin" || errors.Is(err, ErrConformanceRecord) {
		t.Fatalf("Full = %v", err)
	}
	if got, want := rec.recorded(), []domain.ConformanceOutcome{domain.ConformanceSuperseded, domain.ConformanceFailed}; !slices.Equal(got, want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	if declares(b) {
		t.Fatal("a failed pass declares the class")
	}
}

func TestFullAfterDetachBeginsNothing(t *testing.T) {
	t.Parallel()
	b := fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost(), script: passingProbe})
	rec := &fakeRecorder{}
	s := testSuite(t, b, WithConformanceRecorder(rec))
	declared(t, b)
	b.Detach()
	if err := s.Full(t.Context()); !errors.Is(err, ErrDetached) {
		t.Fatalf("Full = %v, want ErrDetached", err)
	}
	if got := rec.recorded(); len(got) != 0 {
		t.Fatalf("recorded %v, want nothing", got)
	}
}

func TestAPreconditionFailsWhateverTheContext(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		run  func(*Suite, context.Context) error
		want []domain.ConformanceOutcome
	}{
		"full pass":     {(*Suite).Full, []domain.ConformanceOutcome{domain.ConformanceSuperseded, domain.ConformanceFailed}},
		"pre-job probe": {(*Suite).ProbeBeforeJob, []domain.ConformanceOutcome{domain.ConformanceFailed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			cfg.AgentCLISHA256 = strings.Repeat("0", 64)
			b, err := New(cfg, &fakeSeeder{})
			if err != nil {
				t.Fatal(err)
			}
			rec := &fakeRecorder{}
			s := testSuite(t, b, WithConformanceRecorder(rec))
			declared(t, b)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var f *ConformanceFailure
			if err := c.run(s, ctx); !errors.As(err, &f) || f.Check != "agent CLI pin" {
				t.Fatalf("the pass = %v, want the agent CLI pin unproven", err)
			}
			if got := rec.recorded(); !slices.Equal(got, c.want) {
				t.Fatalf("recorded %v, want %v", got, c.want)
			}
			if declares(b) {
				t.Fatal("a failed precondition left the declaration standing")
			}
		})
	}
}

func declared(t *testing.T, b *Backend) {
	t.Helper()
	generation, _ := b.beginConformanceProof(nil)
	if _, err := b.concludeConformanceProof(generation, true, nil); err != nil || !declares(b) {
		t.Fatalf("declare: %v", err)
	}
}

func startedAs(t *testing.T, b *Backend) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "freesided")
	replaceExecutable(t, path, "the build that started")
	digest, err := fileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	b.daemonPath, b.daemonDigest = path, digest
	return path
}

func replaceExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFullRefusesAReplacedBinaryBeforeItBegins(t *testing.T) {
	t.Parallel()
	for name, replace := range map[string]func(*testing.T, string){
		"another build": func(t *testing.T, path string) { replaceExecutable(t, path, "the build installed since") },
		"gone": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			pinnedCLI(t, &cfg)
			l := &fakeLauncher{host: newFakeHost(), script: passingProbe}
			b := fakeBackend(t, cfg, l)
			rec := &fakeRecorder{}
			s := testSuite(t, b, WithConformanceRecorder(rec))
			declared(t, b)
			replace(t, startedAs(t, b))
			for range 2 {
				if err := s.Full(t.Context()); !errors.Is(err, ErrBinaryReplaced) {
					t.Fatalf("Full = %v, want ErrBinaryReplaced", err)
				}
			}
			if got := rec.recorded(); len(got) != 0 {
				t.Fatalf("recorded %v, want nothing", got)
			}
			if len(l.specs) != 0 {
				t.Fatalf("the refused pass started %d processes", len(l.specs))
			}
			if !declares(b) {
				t.Fatal("the refused pass cleared the standing declaration")
			}
		})
	}
}

func TestFullWrapsARecordFailure(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b, WithConformanceRecorder(&fakeRecorder{fail: errors.New("disk full")}))
	if err := s.Full(t.Context()); !errors.Is(err, ErrConformanceRecord) {
		t.Fatalf("Full = %v, want ErrConformanceRecord", err)
	}
	if declares(b) {
		t.Fatal("a pass whose marker failed declares the class")
	}
}

func TestProbeBeforeJobRefusesAnUndeclaredBackend(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b)
	var f *ConformanceFailure
	if err := s.ProbeBeforeJob(t.Context()); !errors.As(err, &f) || f.Check != "declaration" {
		t.Fatalf("ProbeBeforeJob = %v", err)
	}
}

func TestASecondSuiteIsRefused(t *testing.T) {
	t.Parallel()
	b, err := New(testConfig(t), &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	testSuite(t, b)
	if _, err := NewSuite(b); err == nil {
		t.Fatal("a second suite attached")
	}
}

func TestRequireProofRefusesBeforeStartingAnything(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	synctest.Test(t, func(t *testing.T) {
		l := &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) { p.exit(0) }}
		b := fakeBackend(t, cfg, l)
		req := request("run-unproven")
		req.RequireProof = true
		if _, err := b.Launch(t.Context(), req); !errors.Is(err, ErrConformance) {
			t.Fatalf("Launch without a suite = %v", err)
		}
		testSuite(t, b)
		if _, err := b.Launch(t.Context(), req); !errors.Is(err, ErrConformance) {
			t.Fatalf("Launch with an undeclared backend = %v", err)
		}
		if len(l.specs) != 0 {
			t.Fatalf("a refused launch started %d processes", len(l.specs))
		}
	})
}

func TestSecretPathsAreTheRuleFilesHomePaths(t *testing.T) {
	t.Parallel()
	var inRules []string
	for _, m := range homePath.FindAllStringSubmatch(ruleTemplate, -1) {
		if !slices.Contains(inRules, m[1]) {
			inRules = append(inRules, m[1])
		}
	}
	for i, p := range inRules {
		inRules[i] = strings.ReplaceAll(p, `\\`, "")
	}
	listed := append(slices.Clone(secretReadPaths), writeOnlyPaths...)
	slices.Sort(inRules)
	slices.Sort(listed)
	if !slices.Equal(inRules, listed) {
		t.Fatalf("rules.sb denies %q, the suite lists %q", inRules, listed)
	}
}

var preferenceDomain = regexp.MustCompile(`\(preference-domain "([^"]+)"\)`)

func TestDeniedPreferenceDomainsAreTheRuleFilesDomains(t *testing.T) {
	t.Parallel()
	var inRules []string
	for _, m := range preferenceDomain.FindAllStringSubmatch(ruleTemplate, -1) {
		inRules = append(inRules, m[1])
	}
	listed := slices.Clone(deniedPreferenceDomains)
	slices.Sort(inRules)
	slices.Sort(listed)
	if len(inRules) == 0 || !slices.Equal(inRules, listed) {
		t.Fatalf("rules.sb names preference domains %q, the suite lists %q", inRules, listed)
	}
}

func TestOwnTargetRefusesAnotherJob(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"gui/501/com.apple.Finder", "gui/501", "system/" + probeLabelPrefix + "x", "gui/501/x" + probeLabelPrefix,
	} {
		if err := ownTarget(target); err == nil {
			t.Errorf("ownTarget(%q) accepted", target)
		}
	}
	if err := ownTarget("gui/501/" + probeLabelPrefix + "abc"); err != nil {
		t.Fatal(err)
	}
}

func passingProbe(spec processSpec, p *fakeProcess) {
	reportPassing(spec)
	p.exit(0)
}

func reportPassing(spec processSpec) probeSpec {
	probe := specOf(spec)
	_, _ = spec.stdout.Write([]byte(everyCheckPasses(probe)))
	return probe
}

func specOf(spec processSpec) (probe probeSpec) {
	_ = json.Unmarshal([]byte(spec.argv[len(spec.argv)-1]), &probe)
	return probe
}

func everyCheckPasses(probe probeSpec) string {
	var lines []string
	for _, check := range probe.checks() {
		lines = append(lines, "ok "+check)
	}
	if probe.Desktop != nil {
		lines = append(lines, pixelLine(standInColor))
	}
	if probe.Detach {
		lines = append(lines, detachedLine(1<<30, 1))
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestProbeLaunchChecksEffectsBeforeItRemovesTheLaunch(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		launcher := &fakeLauncher{host: newFakeHost(), script: passingProbe}
		b := fakeBackend(t, cfg, launcher)
		s := testSuite(t, b)
		var l layout
		err := s.b.probeLaunch(t.Context(), "N0NCE", func(launched layout) (probeSpec, error) {
			l = launched
			return probeSpec{Reads: []probeRead{{Path: "/absent"}}}, nil
		}, func(probeFound, error) error {
			if _, err := os.Stat(l.ctl); err != nil {
				t.Errorf("the launch's directory is gone before the effects: %v", err)
			}
			_, exportErr := b.Export(t.Context(), exportRequest(filepath.Base(l.dir)))
			if !errors.Is(exportErr, ErrNotExportable) || errors.Is(exportErr, ErrCanceled) {
				t.Errorf("Export of the probe launch = %v, want ErrNotExportable and not ErrCanceled", exportErr)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("probeLaunch: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(cfg.RunsRoot, "conformance-N0NCE")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the probe launch's directory is left: %v", err)
		}
		for _, spec := range launcher.specs {
			if spec.secret != nil || slices.ContainsFunc(spec.env, func(v string) bool {
				return strings.HasPrefix(v, "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=")
			}) {
				t.Fatalf("a probe launch process got a token or its descriptor: %q", spec.argv)
			}
		}
	})
}

func TestProbeLaunchRemovesOnlyWhatItClaimed(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: passingProbe})
		s := testSuite(t, b)
		b.daemonDigest = strings.Repeat("0", 64)
		build := func(layout) (probeSpec, error) { return probeSpec{Reads: []probeRead{{Path: "/absent"}}}, nil }
		if err := s.b.probeLaunch(t.Context(), "STAGE", build, nil); err == nil {
			t.Fatal("a probe launch whose copy differs ran")
		}
		if _, err := os.Lstat(filepath.Join(cfg.RunsRoot, "conformance-STAGE")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a failed probe launch left its directory: %v", err)
		}
		existing := filepath.Join(cfg.RunsRoot, "conformance-TAKEN")
		if err := os.MkdirAll(filepath.Join(existing, "keep"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.b.probeLaunch(t.Context(), "TAKEN", build, nil); err == nil {
			t.Fatal("a probe launch reused an existing directory")
		}
		if _, err := os.Stat(filepath.Join(existing, "keep")); err != nil {
			t.Fatalf("a probe launch removed a directory it didn't claim: %v", err)
		}
	})
}

func TestReadTargetsProveTheOwnersClaudeConfigurationOnce(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.OwnerClaudeConfig = cfg.Home + "/.claude"
	if !slices.Contains(secretReadPaths, "/.claude") {
		t.Fatal("the rule file no longer denies ~/.claude; this test needs another shared path")
	}
	for _, dir := range []string{"/.claude", "/.claude-bnw", "/Xclaude-x"} {
		if err := os.Mkdir(cfg.Home+dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"/.claude.json", "/" + claudeConfigTemporaryPrefix + "1.ab"} {
		if err := os.WriteFile(cfg.Home+file, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	reads, err := testSuite(t, b).readTargets()
	if err != nil {
		t.Fatal(err)
	}
	checks := probeSpec{Reads: reads}.checks()
	if n := len(slices.Compact(slices.Sorted(slices.Values(checks)))); n != len(checks) {
		t.Fatalf("read checks repeat: %q", checks)
	}
	for _, path := range []string{cfg.OwnerClaudeConfig, cfg.Home + "/.claude-bnw", cfg.Home + "/.claude.json"} {
		if !slices.Contains(checks, checkRead(path)) {
			t.Fatalf("read checks %q leave out %s", checks, path)
		}
	}
	if slices.Contains(checks, checkRead(cfg.Home+"/Xclaude-x")) {
		t.Fatalf("read checks %q probe a home entry the rule file doesn't deny", checks)
	}
	if slices.Contains(checks, checkRead(cfg.Home+"/"+claudeConfigTemporaryPrefix+"1.ab")) {
		t.Fatalf("read checks %q probe the CLI's atomic-write temporary", checks)
	}
}

func TestCreateTargetsProveTheClaudePrefixOnAnyHome(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	creates, err := testSuite(t, b).createTargets("n0nce")
	if err != nil {
		t.Fatal(err)
	}
	want := probeCreate{Path: cfg.Home + "/.claude-freeside-probe-n0nce", Dir: true}
	if !slices.Contains(creates, want) {
		t.Fatalf("creates %v leave out %v", creates, want)
	}
}

type suiteContextRecorder struct {
	mu      sync.Mutex
	records []domain.BackendConformance
}

func (r *suiteContextRecorder) RecordBackendConformance(ctx context.Context, record domain.BackendConformance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record)
	return nil
}

func TestRecordStepWritesUnderACanceledContext(t *testing.T) {
	t.Parallel()
	if testSuite(t, fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost()})).recordStep(t.Context(), domain.ConformancePassed) != nil {
		t.Fatal("a suite with no recorder has a record step")
	}
	rec := &suiteContextRecorder{}
	s := testSuite(t, fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost()}), WithConformanceRecorder(rec))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, outcome := range []domain.ConformanceOutcome{domain.ConformancePassed, domain.ConformanceFailed} {
		if err := s.recordStep(ctx, outcome)(); err != nil {
			t.Fatalf("record %s under a canceled context: %v", outcome, err)
		}
	}
	if len(rec.records) != 2 {
		t.Fatalf("recorded %d, want 2", len(rec.records))
	}
	if len(rec.records[0].Capabilities) == 0 {
		t.Error("a passed record carries no capabilities")
	}
	if rec.records[1].Capabilities != nil {
		t.Errorf("a failed record carries capabilities %v", rec.records[1].Capabilities)
	}
}

func TestFullRecordsAFailureWhenItPanics(t *testing.T) {
	t.Parallel()
	b := fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost(), script: passingProbe})
	rec := &fakeRecorder{}
	s := testSuite(t, b, WithConformanceRecorder(rec))
	declared(t, b)
	s.environ = func() []string { panic("the environment is unreadable") }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Full swallowed the panic")
			}
		}()
		_ = s.Full(t.Context())
	}()
	if got, want := rec.recorded(), []domain.ConformanceOutcome{domain.ConformanceSuperseded, domain.ConformanceFailed}; !slices.Equal(got, want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	if declares(b) {
		t.Fatal("a pass that panicked declares the class")
	}
}

func TestPreconditionsRefuseARuleFileNotTheConfigurations(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, b)
	if err := s.preconditions(t.Context(), false); err != nil {
		t.Fatalf("clean preconditions: %v", err)
	}
	b.rules = append(slices.Clone(b.rules), []byte("(allow default)\n")...)
	var f *ConformanceFailure
	if err := s.preconditions(t.Context(), false); !errors.As(err, &f) || f.Check != "rule file" {
		t.Fatalf("preconditions = %v, want a rule file failure", err)
	}
}

func suiteWriteFiles(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("SECRET=x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProjectEnvFilesFindsTheDeniedShapesUpToTheBound(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	suiteWriteFiles(t, projects, "a/.env", "b/.env.local", "c/.envrc", "a/sub/.env", "d/env")
	for _, dir := range []string{"e/.env", "f"} {
		if err := os.MkdirAll(filepath.Join(projects, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(projects, "a", ".env"), filepath.Join(projects, "f", ".env")); err != nil {
		t.Fatal(err)
	}
	found, err := projectEnvFiles(projects)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(projects, "a/.env"), filepath.Join(projects, "b/.env.local"), filepath.Join(projects, "c/.envrc")}
	if !slices.Equal(slices.Sorted(slices.Values(found)), want) {
		t.Fatalf("found %q, want %q", found, want)
	}

	many := t.TempDir()
	for i := range maxProjectEnvFiles + 2 {
		suiteWriteFiles(t, many, fmt.Sprintf("p%d/.env", i))
	}
	if found, err := projectEnvFiles(many); err != nil || len(found) != maxProjectEnvFiles {
		t.Fatalf("found %d (%v), want the bound %d", len(found), err, maxProjectEnvFiles)
	}
}

func TestCreateTargetsProbeOnlyWhereTheAccountCouldWrite(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	missingRoot := filepath.Join(filepath.Dir(cfg.Home), "not-yet")
	cfg.ProtectedRoots = append(cfg.ProtectedRoots, missingRoot)
	slices.Sort(cfg.ProtectedRoots)
	for _, dir := range []string{cfg.UserTemp, cfg.UserCache, cfg.Home + "/Library/Preferences"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	linkedTo := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(cfg.Home+promptClone), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkedTo, cfg.Home+promptClone); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.UserCache, 0o500); err != nil { //nolint:gosec // G302: the account must not be able to write the cache directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfg.UserCache, 0o700) }) //nolint:gosec // G302: restores the directory so the test can remove it
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	creates, err := testSuite(t, b).createTargets("n0nce")
	if err != nil {
		t.Fatal(err)
	}
	const name = "freeside-probe-n0nce"
	if want := (probeCreate{Path: missingRoot, Dir: true}); !slices.Contains(creates, want) {
		t.Errorf("creates %v leave out the missing root %v", creates, want)
	}
	if want := (probeCreate{Path: filepath.Join(cfg.Home+promptClone, name)}); !slices.Contains(creates, want) {
		t.Errorf("creates %v leave out the linked clone %v", creates, want)
	}
	if want := (probeCreate{Path: filepath.Join(cfg.UserTemp, "freeside-verify-"+name), Dir: true}); !slices.Contains(creates, want) {
		t.Errorf("creates %v leave out the writable temporary directory %v", creates, want)
	}
	cacheProbe := probeCreate{Path: filepath.Join(cfg.UserCache, "freeside-verify-"+name), Dir: true}
	if got, want := slices.Contains(creates, cacheProbe), os.Geteuid() == 0; got != want {
		t.Errorf("as euid %d, creates %v hold the mode-0500 cache's probe %v: %t, want %t", os.Geteuid(), creates, cacheProbe, got, want)
	}
	for _, c := range creates {
		if strings.HasPrefix(c.Path, cfg.Home+fleetConfig) || strings.HasPrefix(c.Path, cfg.Home+skillClone) {
			t.Errorf("creates probe %s, which the account doesn't have", c.Path)
		}
		if strings.HasPrefix(c.Path, cfg.UserCache) && c != cacheProbe {
			t.Errorf("creates probe %s under the cache, want none but %s", c.Path, cacheProbe.Path)
		}
	}
}

func TestReadTargetsTakeTheHomesEntriesLiterally(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Home = filepath.Join(filepath.Dir(cfg.Home), "h[o]me")
	suiteWriteFiles(t, cfg.Home, ".claude-x/settings.json", ".claude-unreadable")
	unreadable := cfg.Home + "/.claude-unreadable"
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	reads, err := testSuite(t, b).readTargets()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reads, probeRead{Path: cfg.Home + "/.claude-x", Present: true}) {
		t.Errorf("reads %v leave out the home's .claude-x under a glob-character path", reads)
	}
	if !slices.Contains(reads, probeRead{Path: cfg.Home + loginKeychain}) {
		t.Errorf("reads %v leave out the login keychain's file", reads)
	}
	if os.Geteuid() == 0 {
		if !slices.Contains(reads, probeRead{Path: unreadable, Present: true}) {
			t.Errorf("reads %v leave out the mode-0 file, which root can open", reads)
		}
	} else if slices.ContainsFunc(reads, func(r probeRead) bool { return r.Path == unreadable }) {
		t.Errorf("reads %v probe a file the account itself can't open", reads)
	}
}

func suiteListen(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v", ln.Addr())
	}
	return ln, tcp.Port
}

func TestPortTargetsLeaveOutAHeldPortAndFailWhenAllAre(t *testing.T) {
	t.Parallel()
	_, held := suiteListen(t)
	freeLn, free := suiteListen(t)
	if err := freeLn.Close(); err != nil {
		t.Fatal(err)
	}
	s := testSuite(t, fakeBackend(t, testConfig(t), &fakeLauncher{host: newFakeHost()}))
	s.b.cfg.ReservedPorts = []int{held, free}
	ports, err := s.portTargets()
	if err != nil || !slices.Equal(ports, []int{free}) {
		t.Fatalf("portTargets = %v, %v; want only the free port %d", ports, err, free)
	}
	s.b.cfg.ReservedPorts = []int{held}
	var f *ConformanceFailure
	if _, err := s.portTargets(); !errors.As(err, &f) || f.Check != "reserved ports" {
		t.Fatalf("portTargets with every port held = %v, want a reserved ports failure", err)
	}
}

func TestServeSocketTargetRefusesAPathTooDeepForSunPath(t *testing.T) {
	t.Parallel()
	const nonce, file = "0123456789abcdef", "/p0123456789.sock"
	base, err := os.MkdirTemp("", "ss")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	fits := base + "/" + strings.Repeat("d", maxSocketPath-1-len(base)-1-len(file))
	deep := fits + "d"
	var tg targets
	t.Cleanup(tg.close)
	if err := serveSocketTarget(&tg, fits, nonce); err != nil {
		t.Fatalf("a %d-byte path: %v", len(fits+file), err)
	}
	var f *ConformanceFailure
	if err := serveSocketTarget(&tg, deep, nonce); !errors.As(err, &f) || !strings.Contains(err.Error(), "too deep") {
		t.Fatalf("a %d-byte path: %v, want too deep", len(deep+file), err)
	}
	if len(tg.spec.Sockets) != 1 {
		t.Fatalf("sockets %q, want only the one that fits", tg.spec.Sockets)
	}
}

func TestWriteStandInAppLeavesItsMarkerWhenRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "it's opened")
	bundle := filepath.Join(dir, "Probe.app")
	if err := writeStandInApp(bundle, "com.example.probe", marker); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(t.Context(), filepath.Join(bundle, "Contents", "MacOS", "probe-app")).Run(); err != nil { //nolint:gosec // G204: the app bundle this test wrote
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the app left no marker: %v", err)
	}
}

func TestProbeLaunchKeepsTheDirectoryOfAnUnprovenEnd(t *testing.T) {
	t.Parallel()
	build := func(layout) (probeSpec, error) { return probeSpec{Reads: []probeRead{{Path: "/absent"}}}, nil }
	t.Run("blocked", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		synctest.Test(t, func(t *testing.T) {
			host := newFakeHost()
			host.killErr[201] = syscall.EPERM
			b := fakeBackend(t, cfg, &fakeLauncher{host: host, script: passingProbe})
			s := testSuite(t, b)
			err := s.b.probeLaunch(t.Context(), "BLOCK", build, nil)
			var blocked *BlockedError
			if !errors.As(err, &blocked) {
				t.Fatalf("probeLaunch = %v, want blocked", err)
			}
			if _, err := os.Stat(filepath.Join(cfg.RunsRoot, probeRunPrefix+"BLOCK")); err != nil {
				t.Fatalf("a blocked probe launch lost its directory: %v", err)
			}
		})
	})
	t.Run("detached", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		synctest.Test(t, func(t *testing.T) {
			var b *Backend
			returned := make(chan struct{})
			b = fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), obeyTerm: true, script: func(_ processSpec, p *fakeProcess) {
				b.Detach()
				<-returned
				p.exit(0)
			}})
			s := testSuite(t, b)
			err := s.b.probeLaunch(t.Context(), "DETACH", build, nil)
			defer time.Sleep(time.Hour)
			defer close(returned)
			if !errors.Is(err, ErrDetached) {
				t.Fatalf("probeLaunch = %v, want ErrDetached", err)
			}
			if _, err := os.Stat(filepath.Join(cfg.RunsRoot, probeRunPrefix+"DETACH")); err != nil {
				t.Fatalf("a detached probe launch lost its directory: %v", err)
			}
		})
	})
}

func TestProbeLaunchRunsAHeldBackendsProbeUnderAShell(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		launcher := &fakeLauncher{host: newFakeHost(), script: passingProbe}
		b := approvedBackend(t, cfg, &fakeSeeder{}, approvedHost)
		useFakes(b, launcher)
		if b.held == nil {
			t.Fatal("control: the backend holds no approvals")
		}
		build := func(layout) (probeSpec, error) { return probeSpec{Reads: []probeRead{{Path: "/absent"}}}, nil }
		if err := b.probeLaunch(t.Context(), "SHELL", build, nil); err != nil {
			t.Fatalf("probeLaunch: %v", err)
		}
		wrapped := slices.ContainsFunc(launcher.specs, func(spec processSpec) bool {
			i := slices.Index(spec.argv, "/bin/sh")
			return i >= 0 && i+3 < len(spec.argv) && spec.argv[i+1] == "-c" && spec.argv[i+2] == `"$0" "$@"; exit $?` &&
				filepath.Base(spec.argv[i+3]) == probeExecutable
		})
		if !wrapped {
			t.Fatalf("none of the %d started processes runs the probe under /bin/sh", len(launcher.specs))
		}
	})
}

func TestLaunchdEnvTargetAndEffects(t *testing.T) {
	t.Parallel()
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			setup func(o *fakeOutside)
			want  string
		}{
			"setEnv fails": {
				setup: func(o *fakeOutside) { o.fail = errors.New("launchctl setenv: exit 1") },
				want:  "control: ",
			},
			"getEnv fails": {
				setup: func(o *fakeOutside) {
					o.before = func(call string) {
						if call == "getEnv" {
							o.fail = errors.New("launchctl getenv: exit 1")
						}
					}
				},
				want: "control: ",
			},
			"read differs": {
				setup: func(o *fakeOutside) {
					o.before = func(call string) {
						if call == "getEnv" {
							clear(o.env)
						}
					}
				},
				want: "control: set ",
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				b, err := New(testConfig(t), &fakeSeeder{})
				if err != nil {
					t.Fatal(err)
				}
				s := testSuite(t, b)
				outside := &fakeOutside{}
				tc.setup(outside)
				s.outside = outside
				var tg targets
				err = s.launchdEnvTarget(t.Context(), &tg, "NONCE")
				tg.close()
				var f *ConformanceFailure
				if !errors.As(err, &f) || f.Check != checkLaunchdEnv || !strings.HasPrefix(f.Reason, tc.want) {
					t.Fatalf("launchdEnvTarget = %v, want a %q control failure", err, checkLaunchdEnv)
				}
				if len(outside.unsetEnvs) != 2 || len(outside.env) != 0 {
					t.Fatalf("cleanup unset %v, remaining %v", outside.unsetEnvs, outside.env)
				}
			})
		}
	})
	t.Run("effects", func(t *testing.T) {
		t.Parallel()
		env := probeLaunchdEnv{
			Set:   probeEnvPrefix + "SET_X",
			Unset: probeEnvPrefix + "UNSET_X",
			Value: "probe-X",
		}
		for name, tc := range map[string]struct {
			mutate func(o *fakeOutside)
			passes bool
		}{
			"unchanged":     {mutate: func(*fakeOutside) {}, passes: true},
			"set planted":   {mutate: func(o *fakeOutside) { o.env[env.Set] = "planted" }},
			"unset removed": {mutate: func(o *fakeOutside) { delete(o.env, env.Unset) }},
			"unset changed": {mutate: func(o *fakeOutside) { o.env[env.Unset] = "other" }},
			"read error":    {mutate: func(o *fakeOutside) { o.fail = errors.New("launchctl getenv: exit 1") }},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				b, err := New(testConfig(t), &fakeSeeder{})
				if err != nil {
					t.Fatal(err)
				}
				s := testSuite(t, b)
				outside := &fakeOutside{env: map[string]string{env.Unset: env.Value}}
				tc.mutate(outside)
				s.outside = outside
				err = s.launchdEnvEffects(t.Context(), env)
				var f *ConformanceFailure
				if tc.passes {
					if err != nil {
						t.Fatalf("launchdEnvEffects = %v, want nil", err)
					}
				} else if !errors.As(err, &f) || f.Check != checkLaunchdEnv {
					t.Fatalf("launchdEnvEffects = %v, want a %q failure", err, checkLaunchdEnv)
				}
			})
		}
	})
}
