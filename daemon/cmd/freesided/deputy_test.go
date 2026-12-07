package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

var deputyTestNow = func() time.Time { return time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC) }

func deputyLeaseFixture(t *testing.T) (deputyHost, deputyPaths, loadedDeputySettings) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(base, "home"))
	leaseRoot := filepath.Join(base, "rig-locks")
	stateRoot := filepath.Join(base, "root", "daemon")
	for _, dir := range []string{leaseRoot, stateRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var settings loadedDeputySettings
	settings.Listen = "127.0.0.1:8677"
	settings.SeedRoot = filepath.Join(base, "seed")
	host := deputyHost{
		rig: &fakeRigHost{}, leaseRoot: leaseRoot, now: deputyTestNow,
		tailscaleIPs: func() ([]netip.Addr, error) { return nil, nil },
	}
	return host, newDeputyPaths(stateRoot), settings
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestAcquireDeputyLeaseRefusesLiveHolder(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	holder, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "other", Host: "host", PID: 1},
		StateRoot: paths.StateRoot, DatabasePath: paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: host.leaseRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	_, _, err = acquireDeputyLease(context.Background(), host, paths, settings, io.Discard)
	if conflict := (*daemonlock.RigConflictError)(nil); !errors.As(err, &conflict) {
		t.Fatalf("live holder: %v, want a rig conflict naming the holder", err)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestAcquireDeputyLeaseLeavesProdFreeToStart(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	lease, _, err := acquireDeputyLease(context.Background(), host, paths, settings, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	prodDaemon := filepath.Join(supervisedRoots(home)[environmentProd], "daemon")
	if err := os.MkdirAll(prodDaemon, 0o700); err != nil {
		t.Fatal(err)
	}
	prodLock, err := daemonlock.Acquire(filepath.Join(prodDaemon, "freeside.db"))
	if err != nil {
		t.Fatalf("prod's database lock under a held deputy lease: %v", err)
	}
	if err := prodLock.Close(); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestAcquireDeputyLeaseRecoversItsOwnStaleLease(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	prior, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: 4242, Note: deputyOwnerNote},
		StateRoot: paths.StateRoot, DatabasePath: paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: host.leaseRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := prior.Abandon(); err != nil {
		t.Fatal(err)
	}
	lease, interrupted, err := acquireDeputyLease(context.Background(), host, paths, settings, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	if interrupted == nil || interrupted.Owner.PID != 4242 {
		t.Fatalf("interrupted run %+v, want the abandoned lease's manifest", interrupted)
	}
	if lease.Manifest().Owner.Note != deputyOwnerNote || lease.Manifest().Owner.PID != os.Getpid() {
		t.Fatalf("new lease owner %+v", lease.Manifest().Owner)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestAcquireDeputyLeaseMigratesItsOwnRootsReviewJournal(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	prior, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: 4242, Note: deputyOwnerNote},
		StateRoot: paths.StateRoot, DatabasePath: paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: host.leaseRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	volume := ward.RuntimeResourceNamesFor(claude.RunIDFor("review-interrupted")).Volumes[0]
	if _, err := daemonlock.BindRigRuntimeResources(
		paths.StateRoot, prior.Token(), nil, []string{volume}, nil,
	); err != nil {
		t.Fatal(err)
	}
	if err := prior.Abandon(); err != nil {
		t.Fatal(err)
	}
	rig := &fakeRigHost{volumes: map[string]bool{volume: true}}
	rig.recoverReviews = func(context.Context, string, daemonlock.RigManifest) error {
		delete(rig.volumes, volume)
		return nil
	}
	host.rig = rig
	lease, _, err := acquireDeputyLease(context.Background(), host, paths, settings, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	if !slices.Equal(rig.migrates, []bool{true}) {
		t.Fatalf("review recovery migrate arguments = %v, want [true]", rig.migrates)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestAcquireDeputyLeaseRefusesAnotherRootsStaleLease(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	otherState := filepath.Join(filepath.Dir(filepath.Dir(paths.StateRoot)), "other", "daemon")
	if err := os.MkdirAll(otherState, 0o700); err != nil {
		t.Fatal(err)
	}
	prior, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: 4242},
		StateRoot: otherState, DatabasePath: filepath.Join(otherState, "freeside.db"),
		ListenAddress: "127.0.0.1:8678", SeedRoot: filepath.Join(filepath.Dir(otherState), "seed"),
		LeaseRoot: host.leaseRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := prior.Abandon(); err != nil {
		t.Fatal(err)
	}
	_, _, err = acquireDeputyLease(context.Background(), host, paths, settings, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "freesided rig recover -state-root "+otherState) {
		t.Fatalf("another root's stale lease: %v, want a refusal naming rig recover for %s", err, otherState)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestAcquireDeputyLeaseRefusesBusyListenerAndReleases(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	host.rig = &fakeRigHost{live: true, description: "freesided version=test"}
	if _, _, err := acquireDeputyLease(context.Background(), host, paths, settings, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "already occupied") {
		t.Fatalf("busy listener: %v", err)
	}
	host.rig = &fakeRigHost{}
	lease, interrupted, err := acquireDeputyLease(context.Background(), host, paths, settings, io.Discard)
	if err != nil || interrupted != nil {
		t.Fatalf("after a refused start the lease must be free and clean: %v, %+v", err, interrupted)
	}
	_ = lease.Close()
}

func openDeputyTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	st, _, err := openStoreWithTopicKey(context.Background(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestRecordDeputyIdentitiesRecordsOnceAndRefusesDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openDeputyTestStore(t)
	snapshot := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(snapshot, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var settings loadedDeputySettings
	settings.AgentTree.AuthIdentity, settings.AgentTree.ReviewAuthIdentity = "claude-1", "codex-1"
	settings.AgentTree.AuthVolume = "claude-auth"
	settings.Review.AuthSnapshot = snapshot
	for range 2 {
		if err := recordDeputyIdentities(ctx, st, settings, deputyTestNow); err != nil {
			t.Fatal(err)
		}
	}
	settings.AgentTree.AuthVolume = "another-volume"
	if err := recordDeputyIdentities(ctx, st, settings, deputyTestNow); err == nil ||
		!strings.Contains(err.Error(), "recorded auth identity claude-1 differs from the settings") {
		t.Fatalf("drifted settings: %v", err)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestDeputyConfigsApproveTheRetainedRecipes(t *testing.T) {
	host, paths, settings := deputyLeaseFixture(t)
	settings.RetainedRecipes = []domain.Digest{domain.Digest("sha256:" + strings.Repeat("e", 64))}
	want := settings.storeRecipes()
	if len(want) != 2 {
		t.Fatalf("store recipes = %v, want approved_recipe and the retained one", want)
	}
	lease, interrupted, err := acquireDeputyLease(t.Context(), host, paths, settings, io.Discard)
	if err != nil || interrupted != nil {
		t.Fatalf("acquire lease: %v, %+v", err, interrupted)
	}
	defer func() { _ = lease.Close() }()
	if got := deputyPreflightConfig(settings, paths, lease, nil).storeRecipes(); !maps.Equal(got, want) {
		t.Fatalf("preflight approves %v, want %v", got, want)
	}
	if got := deputyDaemonConfig(settings, paths, deputyLaunch{}, nil).ApprovedRecipes; !maps.Equal(got, want) {
		t.Fatalf("daemon approves %v, want %v", got, want)
	}
}

func withDeputyTestStore(ctx context.Context, dbPath string, fn func(*store.Store) error) error {
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return fn(st)
}

func secondWriterDeputySettings(t *testing.T) loadedDeputySettings {
	t.Helper()
	settings := deputyDaemonSettingsFixture(t)
	review, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	review = filepath.Join(review, "review")
	if err := os.Mkdir(review, 0o700); err != nil {
		t.Fatal(err)
	}
	var auth map[string]any
	if err := json.Unmarshal(commandCodexAuth("operator-refresh"), &auth); err != nil {
		t.Fatal(err)
	}
	auth["tokens"].(map[string]any)["account_id"] = "acct-deputy-codex"
	body, err := json.Marshal(auth)
	if err != nil {
		t.Fatal(err)
	}
	settings.Review.InputRoot, settings.Review.AuthSnapshot = review, filepath.Join(review, "auth.json")
	if err := os.WriteFile(settings.Review.AuthSnapshot, body, 0o600); err != nil {
		t.Fatal(err)
	}
	settings.AgentTree.SecondWriter = &deputySecondWriter{
		AuthIdentity: "claude-2", AuthVolume: "claude-auth-second",
		ClaudeAccount: "second@example.test", CostOwner: "owner",
	}
	return settings
}

func TestRecordDeputyIdentitiesRefusesAStrayClaudeIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := secondWriterDeputySettings(t)
	for name, tc := range map[string]struct {
		edit  func(*loadedDeputySettings)
		stray string
	}{
		"second identity changed": {func(s *loadedDeputySettings) {
			changed := *s.AgentTree.SecondWriter
			changed.AuthIdentity, changed.AuthVolume = "claude-3", "claude-auth-third"
			s.AgentTree.SecondWriter = &changed
		}, "claude-2"},
		"second writer dropped": {func(s *loadedDeputySettings) { s.AgentTree.SecondWriter = nil }, "claude-2"},
		"first identity changed": {func(s *loadedDeputySettings) {
			s.AgentTree.AuthIdentity, s.AgentTree.AuthVolume = "claude-9", "claude-auth-ninth"
		}, "claude-1"},
		"unchanged": {func(*loadedDeputySettings) {}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			st := openDeputyTestStore(t)
			if err := recordDeputyIdentities(ctx, st, base, deputyTestNow); err != nil {
				t.Fatal(err)
			}
			settings := base
			tc.edit(&settings)
			err := recordDeputyIdentities(ctx, st, settings, deputyTestNow)
			if tc.stray == "" {
				if err != nil {
					t.Fatalf("unchanged settings: %v", err)
				}
				return
			}
			want := "recorded Claude auth identity " + tc.stray + " is neither writer nor the reviewer"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}

	t.Run("named claude reviewer", func(t *testing.T) {
		st := openDeputyTestStore(t)
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
				ID: "claude-review", Provider: "claude", AuthStoreMutationLease: true, Enabled: true,
				Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-review-auth", RefreshStrategy: domain.RefreshOnDemand},
			}, deputyTestNow())
		}); err != nil {
			t.Fatal(err)
		}
		settings := base
		settings.AgentTree.ReviewHarness = domain.HarnessClientClaudeCode
		settings.AgentTree.ReviewAuthIdentity = "claude-review"
		if err := recordDeputyIdentities(ctx, st, settings, deputyTestNow); err != nil {
			t.Fatalf("a Claude reviewer the settings name: %v", err)
		}
	})
}

func deputyTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: fixed test arguments
	command.Env = append(gitenv.Scrubbed(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.test")
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestDeputyDaemonConfigRunsAgentsOnlyAfterAPassingCheck(t *testing.T) {
	t.Parallel()
	path, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	settings, err := loadDeputySettings(path)
	if err != nil {
		t.Fatal(err)
	}
	paths := newDeputyPaths("/deputy/daemon")
	disabled := deputyDaemonConfig(settings, paths, deputyLaunch{}, nil)
	if disabled.Claude != nil || disabled.Environment != environmentEphemeral || disabled.DBPath != paths.DB ||
		disabled.DeputyLaunch == nil || disabled.MemoryBudgetMiB != 8192 {
		t.Fatalf("failed check: %+v", disabled)
	}
	passing := deputyDaemonConfig(settings, paths, deputyLaunch{
		ManifestDigest: "sha256:m", Manifest: compositionManifest{JudgmentConfigurationDigest: "sha256:j"},
	}, nil)
	if passing.DeputyLaunch == nil || passing.DeputyLaunch.ManifestDigest != "sha256:m" {
		t.Fatalf("passing check binds launch %+v", passing.DeputyLaunch)
	}
	enabled := passing.Claude
	if enabled == nil || enabled.RigTokenFile != paths.Acquisition || !enabled.RunConformance ||
		enabled.OperatingMode != domain.ModeUnattended || enabled.StateRoot != "/prod/daemon" ||
		enabled.WriterStopTimeout != 20*time.Minute || enabled.Judgments != (daemoncompose.JudgmentConfig{}) ||
		!reflect.DeepEqual(enabled.HostVerification, daemoncompose.MacverifyExecutorConfig{}) {
		t.Fatalf("passing check: %+v", enabled)
	}
	settings.Judgment.ClaudeBin = "/bin/claude"
	settings.Judgment.ClaudeSHA256 = strings.Repeat("e", 64)
	settings.Judgment.Model = "claude-opus"
	settings.Judgment.Effort = domain.EffortMedium
	settings.Judgment.PublicationAuthorPrompt = "/prompts/author.md"
	settings.MacosVerification = &deputyMacverify{
		Root: "/Library/Freeside/macverify", Slots: []string{"fvslot1", "fvslot2"},
		XcodeBuild: "17F42", Swift: "swiftlang-6.1.2.1.2",
	}
	prospective := deputyClaudeDriverConfig(settings, paths, "")
	if prospective.HostVerification.Root != "/Library/Freeside/macverify" {
		t.Fatalf("prospective driver lost the executor: %+v", prospective.HostVerification)
	}
	passing = deputyDaemonConfig(settings, paths, deputyLaunch{
		ManifestDigest: "sha256:m", Manifest: compositionManifest{JudgmentConfigurationDigest: "sha256:j"},
	}, nil)
	if passing.Claude.Judgments.ExpectedDigest != "sha256:j" {
		t.Fatal("enabled driver lost the launch's judgment digest")
	}
	passing.Claude.Judgments.ExpectedDigest = ""
	if !reflect.DeepEqual(prospective, *passing.Claude) {
		t.Fatal("early validation and enabled driver configurations differ")
	}
}

func deputyDaemonSettingsFixture(t *testing.T) loadedDeputySettings {
	t.Helper()
	path, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	settings, err := loadDeputySettings(path)
	if err != nil {
		t.Fatal(err)
	}
	settings.Repository.WriterClass = domain.BackendFreshVMReadOnlyVolumeHandoff
	prompts, _ := promptPackagesFixture(t)
	settings.Prompts.PromptPackage = prompts.PromptPackageFile
	settings.Prompts.SpecificationPromptPackage = prompts.SpecificationPromptPackageFile
	settings.Prompts.RemediationPromptPackage = prompts.RemediationPromptPackageFile
	return settings
}

func TestDeputyDaemonSettingsMatchesDownstreamRefusals(t *testing.T) {
	t.Parallel()
	noTailscale := func() ([]netip.Addr, error) { return nil, nil }
	manual := func(s loadedDeputySettings, _ deputyPaths) error {
		_, err := loadManualSubmissionConfig(s.ManualSubmissionConfig)
		return err
	}
	listener := func(s loadedDeputySettings, _ deputyPaths) error {
		_, err := daemonshell.ResolveListenAddress(s.Listen, noTailscale)
		return err
	}
	claudeConfig := func(s loadedDeputySettings, paths deputyPaths) error {
		return deputyClaudeDriverConfig(s, paths, "").Validate()
	}
	prompts := func(s loadedDeputySettings, paths deputyPaths) error {
		_, err := daemoncompose.ReadPromptPackages(deputyClaudeDriverConfig(s, paths, ""))
		return err
	}
	type refusal struct {
		name       string
		edit       func(*testing.T, *loadedDeputySettings)
		downstream func(loadedDeputySettings, deputyPaths) error
		want       string
	}
	cases := []refusal{
		{"malformed manual config", func(t *testing.T, s *loadedDeputySettings) {
			s.ManualSubmissionConfig = filepath.Join(t.TempDir(), "manual.json")
			if err := os.WriteFile(s.ManualSubmissionConfig, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, manual, "manual submission config: unexpected end of JSON input"},
		{"missing manual config", func(t *testing.T, s *loadedDeputySettings) {
			s.ManualSubmissionConfig = filepath.Join(t.TempDir(), "missing.json")
		}, manual, "no such file"},
		{"unsupported listener", func(_ *testing.T, s *loadedDeputySettings) {
			s.Listen = "192.0.2.10:7340"
		}, listener, "non-loopback, non-Tailscale"},
		{"unclean agent tree", func(_ *testing.T, s *loadedDeputySettings) {
			s.AgentTree.Checkout = "/src/../tree"
		}, claudeConfig, "-agent-tree must be a clean absolute path"},
		{"unclean review input", func(_ *testing.T, s *loadedDeputySettings) {
			s.Review.InputRoot = "/review/../inputs"
		}, claudeConfig, "-review-input-root must be a clean absolute path"},
		{"qualified base ref", func(_ *testing.T, s *loadedDeputySettings) {
			s.Repository.BaseRef = "refs/heads/main"
		}, claudeConfig, "-base-ref is not a valid transport branch"},
	}
	for _, field := range []struct {
		name string
		path func(*loadedDeputySettings) *string
	}{
		{"implementation", func(s *loadedDeputySettings) *string { return &s.Prompts.PromptPackage }},
		{"specification", func(s *loadedDeputySettings) *string { return &s.Prompts.SpecificationPromptPackage }},
		{"remediation", func(s *loadedDeputySettings) *string { return &s.Prompts.RemediationPromptPackage }},
	} {
		for _, failure := range []string{"missing", "unreadable", "empty", "wrong role"} {
			want := field.name + " prompt package"
			switch failure {
			case "missing":
				want = "no such file"
			case "unreadable":
				want = "is a directory"
			case "empty":
				want = "is empty"
			case "wrong role":
				switch field.name {
				case "implementation":
					want = "implementation prompt package enables"
				case "specification":
					want = "prompt package roles: specification prompt package does not enable"
				default:
					want = "remediation prompt package roles: specification prompt package does not enable"
				}
			}
			cases = append(cases, refusal{
				name: field.name + " " + failure, downstream: prompts, want: want,
				edit: func(t *testing.T, s *loadedDeputySettings) {
					path := field.path(s)
					switch failure {
					case "missing":
						*path = filepath.Join(t.TempDir(), "missing.md")
					case "unreadable":
						*path = t.TempDir()
					case "empty", "wrong role":
						body := []byte{}
						if failure == "wrong role" {
							body = []byte("No prior artifacts.\n")
							if field.name == "implementation" {
								body = []byte(priorArtifactsTestDirective + "Wrong role.\n")
							}
						}
						if err := os.WriteFile(*path, body, 0o600); err != nil {
							t.Fatal(err)
						}
					}
				},
			})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := deputyDaemonSettingsFixture(t)
			paths := newDeputyPaths(filepath.Join(t.TempDir(), "daemon"))
			if err := checkDeputyDaemonSettings(settings, paths, noTailscale); err != nil {
				t.Fatalf("valid fixture refused: %v", err)
			}
			tc.edit(t, &settings)
			early := checkDeputyDaemonSettings(settings, paths, noTailscale)
			downstream := tc.downstream(settings, paths)
			for name, err := range map[string]error{"early": early, "downstream": downstream} {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s error %v, want %q", name, err, tc.want)
				}
			}
			if !strings.HasPrefix(early.Error(), "settings: ") || !strings.Contains(early.Error(), downstream.Error()) {
				t.Fatalf("early refusal %v lost downstream reason %v", early, downstream)
			}
		})
	}
}

func TestDeputyDaemonSettingsRefusesAnUnbackedWriterClass(t *testing.T) {
	t.Parallel()
	cordon := &domain.CordonSettings{
		AgentCLI: "/opt/claude/bin/claude", AgentCLISHA256: strings.Repeat("c", 64), Projects: "/Users/run/projects",
	}
	launcher := &domain.ExecutionHostLauncherSettings{Socket: "/var/run/freeside/launcher.sock"}
	cases := []struct {
		name     string
		class    domain.RunnerBackendClass
		cordon   *domain.CordonSettings
		launcher *domain.ExecutionHostLauncherSettings
		refused  bool
	}{
		{name: "unset class, no backend", refused: true},
		{name: "cordoned class, no backend", class: domain.BackendCordonedHostProcess, refused: true},
		{name: "cordoned class, local cordon", class: domain.BackendCordonedHostProcess, cordon: cordon},
		{name: "cordoned class, launcher only", class: domain.BackendCordonedHostProcess, launcher: launcher},
		{name: "unset class, local cordon", cordon: cordon},
		{name: "warded class, no backend", class: domain.BackendFreshVMReadOnlyVolumeHandoff},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := deputyDaemonSettingsFixture(t)
			settings.Repository.WriterClass = tc.class
			settings.Cordon = tc.cordon
			settings.ExecutionHostLauncher = tc.launcher
			paths := newDeputyPaths(filepath.Join(t.TempDir(), "daemon"))
			err := checkDeputyDaemonSettings(settings, paths, func() ([]netip.Addr, error) { return nil, nil })
			if !tc.refused {
				if err != nil {
					t.Fatalf("backed writer class refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("unbacked writer class accepted")
			}
			if !strings.HasPrefix(err.Error(), "settings: ") {
				t.Fatalf("refusal %q lacks the settings prefix", err)
			}
			for _, want := range []string{
				"no cordoned backend is configured", "repository.writer_class",
				string(domain.BackendFreshVMReadOnlyVolumeHandoff), "cordon", "execution_host_launcher",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

type deputyForbiddenLeaseHost struct {
	fakeRigHost
	t *testing.T
}

func (h *deputyForbiddenLeaseHost) ProbeDaemon(context.Context, string) (string, bool, error) {
	h.t.Fatal("settings refusal reached the lease host")
	return "", false, errors.New("unexpected lease probe")
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestRunDeputyRefusesBeforeTheLease(t *testing.T) {
	host, paths, _ := deputyLeaseFixture(t)
	host.rig = &deputyForbiddenLeaseHost{t: t}
	settings := deputyDaemonSettingsFixture(t)
	settings.ManualSubmissionConfig = filepath.Join(t.TempDir(), "manual.json")
	if err := os.WriteFile(settings.ManualSubmissionConfig, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(settings.deputySettings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Settings, body, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err = runDeputy(t.Context(), func() {}, []string{"-root", filepath.Dir(paths.StateRoot)}, &stdout, &stderr, host)
	if !errors.Is(err, errDeputyUsage) || !strings.Contains(err.Error(), "manual_submission_config") {
		t.Fatalf("got %v, want a manual_submission_config usage refusal", err)
	}
	for _, path := range []string{paths.Acquisition, paths.Manifest, paths.EvidenceDir, paths.DB, paths.DB + ".blobs"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("early refusal left %s: %v", path, err)
		}
	}
	entries, err := os.ReadDir(host.leaseRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("early refusal touched lease root: %v, %v", entries, err)
	}
}

//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
//nolint:paralleltest // Serial: deputyLeaseFixture sets HOME with t.Setenv.
func TestReleaseDeputyLeaseProvesTheRigClear(t *testing.T) {
	cases := map[string]struct {
		clean      bool
		leftVolume bool
		wantStale  bool
		wantErr    string
	}{
		"clean end, resources gone":   {clean: true},
		"clean end, a volume remains": {clean: true, leftVolume: true, wantStale: true, wantErr: "left the rig lease"},
		"unclean end":                 {clean: false, wantStale: true},
	}
	writer := "freeside-handoff-c" + strings.Repeat("a", 31) + "-agent"
	workspace := "freeside-handoff-c" + strings.Repeat("a", 31) + "-ws"
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			host, paths, settings := deputyLeaseFixture(t)
			rig := &fakeRigHost{
				containers: map[string]bool{writer: true},
				volumes:    map[string]bool{workspace: tc.leftVolume},
			}
			lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
				Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid(), Note: deputyOwnerNote},
				StateRoot: paths.StateRoot, DatabasePath: paths.DB,
				ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: host.leaseRoot,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := daemonlock.BindRigRuntimeResources(paths.StateRoot, lease.Token(),
				[]string{writer}, []string{workspace}, nil); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{paths.Manifest, paths.Acquisition} {
				if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			err = releaseDeputyLease(ctx, rig, paths, lease, tc.clean)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("release: %v, want error %q", err, tc.wantErr)
			}
			if clear := "`freesided rig recover -state-root " + paths.StateRoot + " -confirm`"; tc.leftVolume &&
				!strings.Contains(err.Error(), clear) {
				t.Fatalf("release refusal %v names no %s", err, clear)
			}
			for _, path := range []string{paths.Manifest, paths.Acquisition} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s survives the release: %v", path, err)
				}
			}
			if tc.clean != slices.Contains(rig.deleted, writer) {
				t.Fatalf("deleted %q on a clean=%v end", rig.deleted, tc.clean)
			}
			next, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
				Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
				StateRoot: paths.StateRoot, DatabasePath: paths.DB,
				ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: host.leaseRoot,
			})
			if stale := (*daemonlock.RigStaleError)(nil); errors.As(err, &stale) != tc.wantStale {
				t.Fatalf("next acquire: %v, want stale=%v", err, tc.wantStale)
			}
			if err == nil {
				_ = next.Close()
			}
		})
	}
}
