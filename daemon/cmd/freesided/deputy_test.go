package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
			importNoImageRunSettings(t, f.dbPath)
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-section", "execution", "-value", `{"enabled":true}`); err != nil {
				t.Fatal(err)
			}
			if _, err := runSettings(t, t.Context(), "set", "-db", f.dbPath, "-project", "project-widgets", "-section", "enabled", "-value", `{"enabled":true}`); err != nil {
				t.Fatal(err)
			}
		}, wantCode: string(daemoncompose.ExecutionHostCheckFailed), wantText: "seed_root:"},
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

func putLegacyDeputyPreflightCard(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
		names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
		if err != nil {
			return err
		}
		createdAt := deputyTestNow().UTC()
		posture := domain.HealthPostureBlocking
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID:        domain.ItemID(fmt.Sprintf("%s%d", deputyPreflightItemPrefix, state.Revision+1)),
			ProjectID: "project-system", Subject: subject,
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
			Reason:            "The deputy's start-up checks failed, so agent execution stays disabled: images. pull the images. This card closes on the next deputy start whose start-up checks pass; Acknowledge leaves it open.",
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic:  &domain.HealthDiagnostic{Code: "deputy_preflight_failed", Impairs: domain.ImpairedCapabilityUnattendedAdmission},
			DisplayNames:      names, ItemVersion: 1,
			InterruptionClass: domain.InterruptionExceptional,
			CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
		}, nil)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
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
		launch.OperatingMode != domain.ModeUnattended || !launch.RunConformance {
		t.Fatalf("deputy stored launch = %+v", launch)
	}
	if !slices.Equal(launch.ProviderEndpoints, []string{unattendedProviderEndpoints}) {
		t.Fatalf("provider endpoints = %v", launch.ProviderEndpoints)
	}
}
