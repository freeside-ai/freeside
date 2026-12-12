package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/daemonshell"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var deputyTestNow = func() time.Time { return time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC) }

type deputyRunFixture struct {
	base, home, appState, root, stateRoot, dbPath, prodDaemon string
	host                                                      deputyHost
}

func newDeputyRunFixture(t *testing.T) deputyRunFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	appState, _ := prodAppDirs(t, home)
	root := filepath.Join(base, "deputy")
	stateRoot := filepath.Join(root, "daemon")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	prodDaemon := fakeProdDaemon(t, `echo '{"installation_authority":{"writes":1,"accepts":[1]},"installation_janitor_journal":{"writes":1,"accepts":[1]}}'`)
	return deputyRunFixture{
		base: base, home: home, appState: appState, root: root, stateRoot: stateRoot,
		dbPath: filepath.Join(stateRoot, "freeside.db"), prodDaemon: prodDaemon,
		host: deputyHost{
			now:            deputyTestNow,
			tailscaleIPs:   func() ([]netip.Addr, error) { return nil, nil },
			accountHome:    func() (string, error) { return home, nil },
			physicalMemory: func() (uint64, error) { return 32 << 30, nil },
			prodExecution:  func(context.Context, string) (executionMode, bool, error) { return executionDisabled, false, nil },
		},
	}
}

func (f deputyRunFixture) start(t *testing.T, extraArgs ...string) (ready daemonshell.Readiness, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r, w := io.Pipe()
	var stderr bytes.Buffer
	args := append([]string{"-root", f.root, "-listen", "127.0.0.1:0", "-prod-daemon", f.prodDaemon}, extraArgs...)
	done := make(chan error, 1)
	go func() {
		err := runDeputy(ctx, cancel, args, w, &stderr, f.host)
		_ = w.Close()
		done <- err
	}()
	line, err := bufio.NewReader(r).ReadBytes('\n')
	if err != nil {
		cancel()
		runErr := <-done
		t.Fatalf("deputy did not publish readiness: read=%v run=%v\nstderr=%s", err, runErr, stderr.String())
	}
	if err := json.Unmarshal(line, &ready); err != nil {
		cancel()
		runErr := <-done
		t.Fatalf("readiness JSON %q: %v (run=%v)", line, err, runErr)
	}
	var once sync.Once
	var runErr error
	stop = func() error {
		once.Do(func() {
			cancel()
			runErr = <-done
		})
		return runErr
	}
	t.Cleanup(func() { _ = stop() })
	return ready, stop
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

func withDeputyTestStore(ctx context.Context, dbPath string, fn func(*store.Store) error) error {
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{})
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return fn(st)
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

func deputyDaemonSettingsFixture(t *testing.T) loadedDeputySettings {
	t.Helper()
	path, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	settings, err := loadDeputySettings(path)
	if err != nil {
		t.Fatal(err)
	}
	settings.Repository.ExecutionMode = domain.ExecutionModeWard
	prompts, _ := promptPackagesFixture(t)
	settings.Prompts.PromptPackage = prompts.PromptPackageFile
	settings.Prompts.SpecificationPromptPackage = prompts.SpecificationPromptPackageFile
	settings.Prompts.RemediationPromptPackage = prompts.RemediationPromptPackageFile
	return settings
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

//nolint:paralleltest // Serial: newDeputyRunFixture sets HOME with t.Setenv.
func TestRunDeputyStartsWithoutSettingsJSONHoldsLockAndServesDriverless(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seed     func(*testing.T, deputyRunFixture)
		wantCode string
		wantText string
	}{
		{name: "no settings", seed: func(*testing.T, deputyRunFixture) {}, wantCode: daemoncompose.ExecutionNotConfiguredCode},
		{name: "execution switch off", seed: func(t *testing.T, f deputyRunFixture) {
			seedTemplateStore(t, f.dbPath)
			settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
			if _, err := runSettings(t, t.Context(), "import", "-db", f.dbPath, "-settings", settingsPath,
				"-container-bin", settingsTestContainer); err != nil {
				t.Fatal(err)
			}
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-section", "execution", "-value", `{"enabled":false}`); err != nil {
				t.Fatal(err)
			}
		}, wantCode: daemoncompose.ExecutionNotConfiguredCode},
		{name: "refused settings", seed: func(t *testing.T, f deputyRunFixture) {
			seedTemplateStore(t, f.dbPath)
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-section", "execution", "-value", `{"enabled":true}`); err != nil {
				t.Fatal(err)
			}
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-project", "project-widgets", "-section", "enabled", "-value", `{"enabled":true}`); err != nil {
				t.Fatal(err)
			}
		}, wantCode: string(daemoncompose.ExecutionSettingsRefused), wantText: "host_tools"},
		{name: "stored composition reaches host check and retries driverless", seed: func(t *testing.T, f deputyRunFixture) {
			seedTemplateStore(t, f.dbPath)
			settingsPath, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
			if _, err := runSettings(t, t.Context(), "import", "-db", f.dbPath, "-settings", settingsPath,
				"-container-bin", settingsTestContainer); err != nil {
				t.Fatal(err)
			}
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-section", "execution", "-value", `{"enabled":true}`); err != nil {
				t.Fatal(err)
			}
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-project", "project-widgets", "-section", "enabled", "-value", `{"enabled":true}`); err != nil {
				t.Fatal(err)
			}
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-section", "host_tools", "-value", `{"container":"/nonexistent/freeside-test/container"}`); err != nil {
				t.Fatal(err)
			}
		}, wantCode: string(daemoncompose.ExecutionHostCheckFailed), wantText: "host_tools.container"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeputyRunFixture(t)
			tc.seed(t, f)
			if _, err := os.Stat(filepath.Join(f.stateRoot, "settings.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("settings.json should be absent: %v", err)
			}
			ready, stop := f.start(t)
			if ready.APIURL == "" {
				t.Fatal("empty api_url")
			}
			if _, err := publish.AcquireAuthorityWriterLock(f.appState); !errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
				t.Fatalf("second holder while deputy runs: %v, want ErrAuthorityWriterLockHeld", err)
			}
			for _, absent := range []string{
				filepath.Join(f.stateRoot, "rig-acquisition.json"),
				filepath.Join(f.stateRoot, "composition-manifest.json"),
			} {
				if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s was created: %v", absent, err)
				}
			}
			leaseRoot := filepath.Join(f.home, ".freeside", "rig-locks")
			if present, err := daemonlock.RigManifestPresent(leaseRoot); err != nil || present {
				t.Fatalf("rig manifest present = %v, %v; deputy must take no rig lease", present, err)
			}
			var health systemHealth
			client, err := newControlClient(f.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := client.get(t.Context(), "/system-health", nil, &health); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range health.Items {
				if item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == tc.wantCode {
					found = true
				}
			}
			if !found {
				t.Fatalf("health items %+v lack %s", health.Items, tc.wantCode)
			}
			if err := stop(); err != nil {
				t.Fatalf("deputy stop: %v", err)
			}
			requireLockFree(t, f.appState)
			if tc.wantText != "" {
				if err := withDeputyTestStore(t.Context(), f.dbPath, func(st *store.Store) error {
					return st.Read(t.Context(), func(tx *store.ReadTx) error {
						items, err := tx.ListOpenAttentionItems(t.Context(), domain.AttentionSystemHealth)
						if err != nil {
							return err
						}
						for _, item := range items {
							if item.HealthDiagnostic != nil && item.HealthDiagnostic.Code == tc.wantCode {
								if !strings.Contains(item.Reason, tc.wantText) {
									t.Errorf("card %q lacks %q", item.Reason, tc.wantText)
								}
							}
						}
						return nil
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

//nolint:paralleltest // Serial: newDeputyRunFixture sets HOME with t.Setenv.
func TestRunDeputyConcludesLegacyPreflightCardsAtStart(t *testing.T) {
	f := newDeputyRunFixture(t)
	seedTemplateStore(t, f.dbPath)
	if err := withDeputyTestStore(t.Context(), f.dbPath, func(st *store.Store) error {
		putLegacyDeputyPreflightCard(t, st)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, stop := f.start(t)
	if err := stop(); err != nil {
		t.Fatalf("deputy stop: %v", err)
	}
	if err := withDeputyTestStore(t.Context(), f.dbPath, func(st *store.Store) error {
		return st.Read(t.Context(), func(tx *store.ReadTx) error {
			open, err := tx.ListOpenAttentionItems(t.Context(), domain.AttentionSystemHealth)
			if err != nil {
				return err
			}
			for _, item := range open {
				if strings.HasPrefix(string(item.ID), deputyPreflightItemPrefix) {
					t.Fatalf("legacy preflight card %s stayed open", item.ID)
				}
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // Serial: newDeputyRunFixture sets HOME with t.Setenv.
func TestRunDeputyRefusesTierAndAuthorityViolations(t *testing.T) {
	t.Run("prod root", func(t *testing.T) {
		f := newDeputyRunFixture(t)
		prodRoot := supervisedRoots(f.home)[environmentProd]
		var stdout, stderr bytes.Buffer
		err := runDeputy(t.Context(), func() {}, []string{
			"-root", prodRoot, "-listen", "127.0.0.1:0", "-prod-daemon", f.prodDaemon,
		}, &stdout, &stderr, f.host)
		if err == nil || !strings.Contains(err.Error(), "prod state root") {
			t.Fatalf("prod root: %v, want prod state root refusal", err)
		}
	})

	t.Run("prod port", func(t *testing.T) {
		f := newDeputyRunFixture(t)
		var stdout, stderr bytes.Buffer
		err := runDeputy(t.Context(), func() {}, []string{
			"-root", f.root, "-listen", "127.0.0.1:7331", "-prod-daemon", f.prodDaemon,
		}, &stdout, &stderr, f.host)
		if err == nil || !strings.Contains(err.Error(), "7331") {
			t.Fatalf("prod port: %v, want port 7331 refusal", err)
		}
	})

	t.Run("stored review input root under prod", func(t *testing.T) {
		f := newDeputyRunFixture(t)
		seedTemplateStore(t, f.dbPath)
		prodReview := filepath.Join(supervisedRoots(f.home)[environmentProd], "review")
		if err := os.MkdirAll(prodReview, 0o700); err != nil {
			t.Fatal(err)
		}
		reviewJSON, err := json.Marshal(domain.InstanceReviewSettings{
			InputRoot: prodReview, AuthMode: "subscription",
			AuthSnapshot: filepath.Join(prodReview, "auth.json"), Instructions: "/review/AGENTS.md",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-section", "review", "-value", string(reviewJSON)); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		err = runDeputy(t.Context(), func() {}, []string{
			"-root", f.root, "-listen", "127.0.0.1:0", "-prod-daemon", f.prodDaemon,
		}, &stdout, &stderr, f.host)
		if err == nil || !strings.Contains(err.Error(), "-review-input-root") {
			t.Fatalf("stored review input root under prod: %v, want -review-input-root refusal", err)
		}
		requireLockFree(t, f.appState)
	})

	t.Run("running executing prod", func(t *testing.T) {
		f := newDeputyRunFixture(t)
		f.host.prodExecution = func(context.Context, string) (executionMode, bool, error) {
			return executionClaude, true, nil
		}
		var stdout, stderr bytes.Buffer
		err := runDeputy(t.Context(), func() {}, []string{
			"-root", f.root, "-listen", "127.0.0.1:0", "-prod-daemon", f.prodDaemon,
		}, &stdout, &stderr, f.host)
		if err == nil || !strings.Contains(err.Error(), "-driver claude") {
			t.Fatalf("executing prod: %v, want -driver claude refusal", err)
		}
		requireLockFree(t, f.appState)
	})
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

func TestDeputyDaemonSettingsRefusesAnUnbackedExecutionMode(t *testing.T) {
	t.Parallel()
	cordon := &domain.CordonSettings{
		AgentCLI: "/opt/claude/bin/claude", AgentCLISHA256: strings.Repeat("c", 64), Projects: "/Users/run/projects",
	}
	launcher := &domain.ExecutionHostLauncherSettings{Socket: "/var/run/freeside/launcher.sock"}
	cases := []struct {
		name     string
		mode     domain.ExecutionMode
		cordon   *domain.CordonSettings
		launcher *domain.ExecutionHostLauncherSettings
		refused  bool
	}{
		{name: "unset mode, no backend", refused: true},
		{name: "cordoned mode, no backend", mode: domain.ExecutionModeCordoned, refused: true},
		{name: "cordoned mode, local cordon", mode: domain.ExecutionModeCordoned, cordon: cordon},
		{name: "cordoned mode, launcher only", mode: domain.ExecutionModeCordoned, launcher: launcher},
		{name: "unset mode, local cordon", cordon: cordon},
		{name: "ward mode, no backend", mode: domain.ExecutionModeWard},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := deputyDaemonSettingsFixture(t)
			settings.Repository.ExecutionMode = tc.mode
			settings.Cordon = tc.cordon
			settings.ExecutionHostLauncher = tc.launcher
			paths := newDeputyPaths(filepath.Join(t.TempDir(), "daemon"))
			err := checkDeputyDaemonSettings(settings, paths, func() ([]netip.Addr, error) { return nil, nil })
			if !tc.refused {
				if err != nil {
					t.Fatalf("backed execution mode refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("unbacked execution mode accepted")
			}
			if !strings.HasPrefix(err.Error(), "settings: ") {
				t.Fatalf("refusal %q lacks the settings prefix", err)
			}
			for _, want := range []string{
				"no cordoned backend is configured", "repository.execution_mode",
				string(domain.ExecutionModeWard), "cordon", "execution_host_launcher",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

func TestDeputyDaemonConfigUsesStoredExecutionAndHeldLock(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	cfg := deputyDaemonConfig("/deputy/daemon/freeside.db", "/deputy/daemon", "/prod", "127.0.0.1:7340", 8192, lock, nil)
	if cfg.Environment != environmentEphemeral || cfg.Claude != nil || cfg.ProdAuthority != nil ||
		cfg.AuthorityLock != lock || cfg.StoredExecution == nil || cfg.MemoryBudgetMiB != 8192 {
		t.Fatalf("deputy config = %+v", cfg)
	}
	launch := cfg.StoredExecution.Launch
	if launch.StateDir != "/deputy/daemon" || launch.RigTokenFile != "" ||
		launch.AppStateDir != "/prod/daemon" || launch.AppCredentialsDir != "/prod/credentials" ||
		launch.ListenPort != 7340 || launch.OperatingMode != domain.ModeUnattended || !launch.RunConformance {
		t.Fatalf("deputy stored launch = %+v", launch)
	}
	if !slices.Equal(launch.ProviderEndpoints, []string{unattendedProviderEndpoints}) {
		t.Fatalf("provider endpoints = %v", launch.ProviderEndpoints)
	}
}
