package daemoncompose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type refusingSeeder struct{}

func (refusingSeeder) FetchBaseWorktree(context.Context, string, string, string, string) error {
	return errors.New("no seed in a composition test")
}

func cordonFixture(t *testing.T) (cordon.BackendConfig, cordon.Account, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string) string {
		p := filepath.Join(base, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cli := filepath.Join(dir("bin"), "claude")
	execfixture.Write(t, cli, []byte("cli"), 0o700)
	cfg := cordon.BackendConfig{
		AgentCLI: cli, AgentCLISHA256: strings.Repeat("a", 64), Projects: dir("projects"),
		ProtectedRoots: []string{dir("other-root")},
		StallLimit:     time.Minute, EndGrace: time.Second, EndProofTimeout: time.Minute,
	}
	account := cordon.Account{Home: dir("home"), UserTemp: dir("temp"), UserCache: dir("cache")}
	return cfg, account, dir("state")
}

func TestCordonUnconfiguredComposesNothing(t *testing.T) {
	t.Parallel()
	composed, err := composeConfiguredCordon(t.Context(), nil, ClaudeDriverConfig{}, refusingSeeder{})
	if err != nil || composed != nil {
		t.Fatalf("composeConfiguredCordon = %v, %v, want none", composed, err)
	}
	if digest := composed.ConfigurationDigest(); digest != "" {
		t.Fatalf("an unconfigured cordon's digest = %q", digest)
	}
}

func TestCordonConfigProtectsTheStateDirectory(t *testing.T) {
	t.Parallel()
	cfg, account, state := cordonFixture(t)
	link := filepath.Join(filepath.Dir(state), "state-link")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	cfg.ProtectedRoots = append(cfg.ProtectedRoots, cfg.ProtectedRoots[0])
	got, err := cordon.NewConfig(cfg, account, link, nil, []int{47004, 47000, 47004})
	if err != nil {
		t.Fatal(err)
	}
	wantRunsRoot, err := cordon.RunsRoot(state)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunsRoot != wantRunsRoot {
		t.Errorf("RunsRoot = %q, want %q under the resolved state directory", got.RunsRoot, wantRunsRoot)
	}
	if want := slices.Sorted(slices.Values([]string{state, cfg.ProtectedRoots[0]})); !slices.Equal(got.ProtectedRoots, want) {
		t.Errorf("ProtectedRoots = %q, want %q", got.ProtectedRoots, want)
	}
	if !slices.Equal(got.ReservedPorts, []int{47000, 47004}) {
		t.Errorf("ReservedPorts = %v, want sorted and unique", got.ReservedPorts)
	}
	if want := cordon.LaunchPath(filepath.Dir(cfg.AgentCLI), account.Home); !slices.Equal(got.Path, want) {
		t.Errorf("Path = %q, want the launch PATH %q", got.Path, want)
	}
	if _, err := cordon.New(got, refusingSeeder{}); err != nil {
		t.Fatalf("the composed configuration doesn't validate: %v", err)
	}
	cfg.Projects = filepath.Join(state, "absent")
	if _, err := cordon.NewConfig(cfg, account, state, nil, nil); err == nil || !strings.Contains(err.Error(), "-cordon-projects") {
		t.Fatalf("a missing projects directory = %v, want a refusal naming the flag", err)
	}
}

func TestCordonConfigProtectsTheDaemonsDirectories(t *testing.T) {
	t.Parallel()
	cfg, account, state := cordonFixture(t)
	cfg.ProtectedRoots = nil
	base := filepath.Dir(state)
	dir := func(name string) string {
		p := filepath.Join(base, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	driver := ClaudeDriverConfig{
		SeedRoot: dir("seed"), StateRoot: dir("app"), CredentialsDir: dir("app-credentials"),
		ReviewInputRoot: dir("review"), HostVerification: MacverifyExecutorConfig{Root: dir("macverify")},
	}
	daemonDirs := cordonDaemonDirs(driver)
	got, err := cordon.NewConfig(cfg, account, state, daemonDirs, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{state, driver.SeedRoot, driver.StateRoot, driver.CredentialsDir, driver.ReviewInputRoot, driver.HostVerification.Root}
	slices.Sort(want)
	if !slices.Equal(got.ProtectedRoots, want) {
		t.Fatalf("ProtectedRoots = %q, want %q", got.ProtectedRoots, want)
	}
	cfg.Database = filepath.Join(state, "freeside.db")
	if _, err := cordon.NewConfig(cfg, account, state, daemonDirs, nil); err != nil {
		t.Fatalf("a database in the state directory = %v", err)
	}
	cfg.Database = filepath.Join(filepath.Dir(cfg.Projects), "freeside.db")
	if _, err := cordon.NewConfig(cfg, account, state, daemonDirs, nil); err == nil || !strings.Contains(err.Error(), "-db") {
		t.Fatalf("a database outside every protected root = %v, want a refusal naming -db", err)
	}
	cfg.Database = ""
	if len(cordonDaemonDirs(ClaudeDriverConfig{})) != 0 {
		t.Fatal("an unset directory is protected")
	}
	if err := os.Remove(driver.CredentialsDir); err != nil {
		t.Fatal(err)
	}
	if _, err := cordon.NewConfig(cfg, account, state, daemonDirs, nil); err == nil ||
		!strings.Contains(err.Error(), "-publication-credentials-dir") {
		t.Fatalf("a missing credentials directory = %v, want a refusal naming its flag", err)
	}
}

func TestComposeCordonBackendOnlyStopsOnAnUnwrittenRecord(t *testing.T) {
	t.Parallel()
	cfg, account, state := cordonFixture(t)
	config, err := cordon.NewConfig(cfg, account, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	failed := &cordon.ConformanceFailure{Check: "read", Reason: "the probe read it"}
	unwritten := errors.Join(failed, cordon.ErrConformanceRecord)

	var calls int
	outcome := error(failed)
	prove := func(context.Context, *cordon.Suite) error { calls++; return outcome }
	proofs := newCordonProofs(st, nil)
	composed, err := ComposeCordonBackend(t.Context(), proofs, config, refusingSeeder{}, prove)
	if err != nil {
		t.Fatalf("a failed pass stopped startup: %v", err)
	}
	if len(composed.Backend.Capabilities()) != 0 {
		t.Fatal("a backend whose pass failed declares")
	}
	if composed.ConfigurationDigest() != composed.Backend.ConfigurationDigest() || composed.ConfigurationDigest() == "" {
		t.Fatal("the composition doesn't report its backend's digest")
	}
	if err := proofs.RunScheduled(t.Context()); err != nil {
		t.Fatalf("a failed scheduled pass = %v, want nil", err)
	}
	outcome = unwritten
	if err := proofs.RunScheduled(t.Context()); !errors.Is(err, cordon.ErrConformanceRecord) {
		t.Fatalf("an unwritten scheduled record = %v, want ErrConformanceRecord", err)
	}
	if calls != 3 {
		t.Fatalf("the pass ran %d times, want once at start and once per scheduled pass", calls)
	}

	if _, err := ComposeCordonBackend(t.Context(), newCordonProofs(st, nil), config, refusingSeeder{}, prove); !errors.Is(err, cordon.ErrConformanceRecord) {
		t.Fatalf("an unwritten record at start = %v, want ErrConformanceRecord", err)
	}
}

func TestStoredCordonSectionComposesTheCordon(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fixture, account, state := cordonFixture(t)
	st := storedDecisionStore(t, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{
		"project-widgets": storedProject("acme/widgets", 42, "main"),
	})
	section, err := json.Marshal(domain.CordonSettings{
		AgentCLI: fixture.AgentCLI, AgentCLISHA256: fixture.AgentCLISHA256, Projects: fixture.Projects,
		ProtectedRoots: fixture.ProtectedRoots,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: domain.InstanceSectionCordon, Value: section, SetBy: "cli:operator",
		}, servedNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	settings, err := LoadRunSettings(ctx, st, "project-widgets")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := storedDriverConfig([]RunSettings{settings}, RunLaunch{StateDir: state, OperatingMode: domain.ModeUnattended})
	if err != nil {
		t.Fatal(err)
	}
	want := fixture
	want.StallLimit, want.EndGrace, want.EndProofTimeout =
		cordon.DefaultStallLimit, cordon.DefaultEndGrace, cordon.DefaultEndProofTimeout
	if !reflect.DeepEqual(cfg.Cordon, want) {
		t.Fatalf("stored cordon composed %+v, want %+v", cfg.Cordon, want)
	}

	config, err := cordon.NewConfig(cfg.Cordon, account, cfg.StateDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.AgentCLI != fixture.AgentCLI || config.Projects != fixture.Projects ||
		!slices.Contains(config.ProtectedRoots, fixture.ProtectedRoots[0]) || config.StallLimit != cordon.DefaultStallLimit {
		t.Fatalf("cordon configuration %+v does not carry the stored section", config)
	}
	failed := &cordon.ConformanceFailure{Check: "read", Reason: "the probe read it"}
	composed, err := ComposeCordonBackend(ctx, newCordonProofs(st, nil), config, refusingSeeder{},
		func(context.Context, *cordon.Suite) error { return failed })
	if err != nil {
		t.Fatalf("compose the stored cordon: %v", err)
	}
	floor, err := domain.RequiredCapabilities(cfg.OperatingMode, domain.BackendCordonedHostProcess, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.CheckCapabilities(composed.Backend, floor); err == nil {
		t.Fatal("a cordon whose pass failed clears the unattended floor")
	}
}

func TestRunningConfigurationDigestReadsTheAdmissionsClass(t *testing.T) {
	t.Parallel()
	cfg, account, state := cordonFixture(t)
	config, err := cordon.NewConfig(cfg, account, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := cordon.New(config, refusingSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	composed := &ComposedCordon{Backend: backend}
	const image = "agent@sha256:image"
	none := func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest { return "" }
	withCordon := runningConfigurationDigestFor(nil, composed, none)
	if got := withCordon(domain.DaemonHostID, domain.BackendCordonedHostProcess, image); got != backend.ConfigurationDigest() || got == "" {
		t.Fatalf("cordoned digest = %q, want the cordon's %q", got, backend.ConfigurationDigest())
	}
	if got := withCordon("mac-studio", domain.BackendCordonedHostProcess, image); got != "" {
		t.Fatalf("cordoned digest on a host with no cordon = %q, want none", got)
	}
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendCredentialFreeHostVerification,
	} {
		if got := withCordon(domain.DaemonHostID, class, image); got != "" {
			t.Fatalf("%s digest = %q, want none from a composition with no ward", class, got)
		}
	}
	configuration := func(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.Digest {
		if class == domain.BackendCordonedHostProcess && host == domain.DaemonHostID {
			t.Errorf("the daemon's cordon's configuration was read from host %s", host)
		}
		return domain.Digest(string(host) + " " + string(class))
	}
	perHost := runningConfigurationDigestFor(nil, composed, configuration)
	for _, class := range domain.AllRunnerBackendClasses {
		want := domain.Digest("")
		if class.RunsUnderCordon() {
			want = domain.Digest("studio " + string(class))
		}
		for name, running := range map[string]func(domain.ExecutionHostID, domain.RunnerBackendClass, string) domain.Digest{
			"with the daemon's cordon": perHost, "without": runningConfigurationDigestFor(nil, nil, configuration),
		} {
			if got := running("studio", class, image); got != want {
				t.Fatalf("%s: %s digest on a named host = %q, want %q", name, class, got, want)
			}
		}
	}
	if got := perHost(domain.DaemonHostID, domain.BackendCordonedHostProcess, image); got != backend.ConfigurationDigest() {
		t.Fatalf("cordoned digest = %q, want the cordon's", got)
	}
	if got := runningConfigurationDigestFor(nil, nil, none)(domain.DaemonHostID, domain.BackendCordonedHostProcess, image); got != "" {
		t.Fatalf("cordoned digest with no cordon = %q, want none", got)
	}
}

func TestAnUnavailablePinComposesTheCordonWithAFailedProof(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit  func(t *testing.T, cfg *cordon.BackendConfig)
		check string
	}{
		"agent CLI version gone": {
			edit: func(_ *testing.T, cfg *cordon.BackendConfig) {
				cfg.AgentCLI = filepath.Join(filepath.Dir(cfg.AgentCLI), "versions", "2.1.3")
			},
			check: "agent CLI pin",
		},
		"agent CLI link dangles": {
			edit: func(t *testing.T, cfg *cordon.BackendConfig) {
				link := filepath.Join(filepath.Dir(cfg.AgentCLI), "claude-link")
				if err := os.Symlink(filepath.Join(filepath.Dir(cfg.AgentCLI), "versions", "2.1.3"), link); err != nil {
					t.Fatal(err)
				}
				cfg.AgentCLI = link
			},
			check: "agent CLI pin",
		},
		"agent CLI parent replaced with a file": {
			edit: func(_ *testing.T, cfg *cordon.BackendConfig) {
				cfg.AgentCLI = filepath.Join(cfg.AgentCLI, "claude")
			},
			check: "agent CLI pin",
		},
		"matching agent CLI in an invalid PATH directory": {
			edit: func(t *testing.T, cfg *cordon.BackendConfig) {
				dir := filepath.Join(filepath.Dir(cfg.AgentCLI), "old:bin")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dir, "claude")
				if err := os.Rename(cfg.AgentCLI, target); err != nil {
					t.Fatal(err)
				}
				cfg.AgentCLI = target
			},
			check: "agent CLI pin",
		},
		"unavailable agent CLI under a directory containing a colon": {
			edit: func(_ *testing.T, cfg *cordon.BackendConfig) {
				cfg.AgentCLI = filepath.Join(filepath.Dir(cfg.AgentCLI), "old:bin", "claude")
			},
			check: "agent CLI pin",
		},
		"agent CLI link moves to an invalid PATH directory": {
			edit: func(t *testing.T, cfg *cordon.BackendConfig) {
				dir := filepath.Join(filepath.Dir(cfg.AgentCLI), "version:2")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dir, "claude")
				if err := os.Rename(cfg.AgentCLI, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, cfg.AgentCLI); err != nil {
					t.Fatal(err)
				}
			},
			check: "agent CLI pin",
		},
		"agent CLI link loops": {
			edit: func(t *testing.T, cfg *cordon.BackendConfig) {
				cfg.AgentCLI += "-loop"
				if err := os.Symlink(cfg.AgentCLI, cfg.AgentCLI); err != nil {
					t.Fatal(err)
				}
			},
			check: "agent CLI pin",
		},
		"agent CLI changed in place": {
			edit: func(t *testing.T, cfg *cordon.BackendConfig) {
				if err := os.WriteFile(cfg.AgentCLI, []byte("updated cli"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			check: "agent CLI pin",
		},
		"Codex CLI version gone": {
			edit: func(_ *testing.T, cfg *cordon.BackendConfig) {
				cfg.CodexCLI = filepath.Join(filepath.Dir(cfg.AgentCLI), "Caskroom", "codex", "0.5.0", "codex")
				cfg.CodexCLISHA256 = strings.Repeat("b", 64)
			},
			check: "Codex CLI pin",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, account, state := cordonFixture(t)
			cfg.AgentCLISHA256 = sha256Hex(t, cfg.AgentCLI)
			tc.edit(t, &cfg)
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			var logged strings.Builder
			proofs := newCordonProofs(st, slog.New(slog.NewTextHandler(&logged, nil)))
			composed, err := composeCordonForAccount(
				t.Context(), proofs, ClaudeDriverConfig{StateDir: state, Cordon: cfg}, account, refusingSeeder{},
			)
			if err != nil {
				t.Fatalf("an unavailable pin stopped startup: %v", err)
			}
			if composed == nil || len(composed.Backend.Capabilities()) != 0 {
				t.Fatal("a cordon with an unavailable pin declares capabilities")
			}
			var record domain.BackendConformance
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				record, _, err = tx.LatestBackendConformance(t.Context(), domain.DaemonHostID, domain.BackendCordonedHostProcess)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if record.Outcome != domain.ConformanceFailed {
				t.Fatalf("newest proof = %q, want failed", record.Outcome)
			}
			if !strings.Contains(logged.String(), tc.check) || !strings.Contains(logged.String(), "refresh-cordon") {
				t.Fatalf("the failed proof's log doesn't name %q and the refresh: %s", tc.check, logged.String())
			}
		})
	}
}

func sha256Hex(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // G304: a test fixture
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
