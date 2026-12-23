package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestParseOnboardConfigInstallWait(t *testing.T) {
	t.Parallel()
	baseArgs := []string{
		"example/repo",
		"-db", "/tmp/freeside.db",
		"-state-dir", "/tmp/freeside-state",
		"-registration-id", "11",
		"-repository-id", "44",
		"-base-ref", "main",
		"-review-config-digest", "sha256:review",
		"-no-image", "-allowed-path", "src/**",
	}
	t.Run("absent flag lasts one hour", func(t *testing.T) {
		cfg, err := parseOnboardConfig(baseArgs, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.InstallWait != time.Hour {
			t.Fatalf("InstallWait = %v, want %v", cfg.InstallWait, time.Hour)
		}
	})
	t.Run("explicit flag overrides the default", func(t *testing.T) {
		cfg, err := parseOnboardConfig(append(slices.Clone(baseArgs), "-install-wait", "15m"), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if want := 15 * time.Minute; cfg.InstallWait != want {
			t.Fatalf("InstallWait = %v, want %v", cfg.InstallWait, want)
		}
	})
}

func TestParseOnboardConfigExternalReviewers(t *testing.T) {
	t.Parallel()
	baseArgs := []string{
		"example/repo",
		"-db", "/tmp/freeside.db",
		"-state-dir", "/tmp/freeside-state",
		"-registration-id", "11",
		"-repository-id", "44",
		"-base-ref", "main",
		"-review-config-digest", "sha256:review",
		"-no-image", "-allowed-path", "src/**",
	}
	t.Run("absent flag admits nobody", func(t *testing.T) {
		cfg, err := parseOnboardConfig(baseArgs, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ExternalReviewers != nil {
			t.Fatalf("ExternalReviewers = %v, want nil", cfg.ExternalReviewers)
		}
	})
	t.Run("repeated flag collects entries", func(t *testing.T) {
		cfg, err := parseOnboardConfig(append(slices.Clone(baseArgs),
			"-external-reviewer", "github:900:maintainer=drive_round",
			"-external-reviewer", "github:41:codex[bot]=drive_round",
		), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		want := []domain.ExternalReviewer{
			{Forge: domain.ExternalReviewForgeGitHub, AccountID: 900, Login: "maintainer", Authority: domain.ExternalReviewDriveRound},
			{Forge: domain.ExternalReviewForgeGitHub, AccountID: 41, Login: "codex[bot]", Authority: domain.ExternalReviewDriveRound},
		}
		if !slices.Equal(cfg.ExternalReviewers, want) {
			t.Fatalf("ExternalReviewers = %v, want %v", cfg.ExternalReviewers, want)
		}
	})
	for _, tt := range []struct {
		name  string
		value string
	}{
		{"no authority", "github:41:codex[bot]"},
		{"no login", "github:41=drive_round"},
		{"empty login", "github:41:=drive_round"},
		{"login with a space", "github:41:codex bot=drive_round"},
		{"account ID not a number", "github:codex[bot]:41=drive_round"},
		{"zero account ID", "github:0:codex[bot]=drive_round"},
		{"unknown forge", "gitlab:41:codex[bot]=drive_round"},
		{"unknown authority", "github:41:codex[bot]=advise"},
		{"empty authority", "github:41:codex[bot]="},
		{"empty value", ""},
	} {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			_, err := parseOnboardConfig(append(slices.Clone(baseArgs), "-external-reviewer", tt.value), io.Discard)
			if err == nil {
				t.Fatalf("accepted -external-reviewer %q", tt.value)
			}
		})
	}
}

func TestParseOnboardConfigProtectedPaths(t *testing.T) {
	t.Parallel()
	baseArgs := []string{
		"example/repo",
		"-db", "/tmp/freeside.db",
		"-state-dir", "/tmp/freeside-state",
		"-registration-id", "11",
		"-repository-id", "44",
		"-base-ref", "main",
		"-review-config-digest", "sha256:review",
		"-no-image", "-allowed-path", "src/**",
	}
	t.Run("absent flag widens nothing", func(t *testing.T) {
		cfg, err := parseOnboardConfig(baseArgs, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(onboardPolicy(cfg).ProtectedPaths, domain.ProtectedPathConfig{}) {
			t.Fatalf("ProtectedPaths = %+v, want every list nil", cfg.ProtectedPaths)
		}
	})
	t.Run("each class fills its field and reaches the policy", func(t *testing.T) {
		cfg, err := parseOnboardConfig(append(slices.Clone(baseArgs),
			"-protected-path", "automation_control=.githooks/**",
			"-protected-path", "reviewer_instruction=REVIEW.md",
			"-protected-path", "git_metadata=.gitmodules.d/**",
			"-protected-path", "verification_control=.freeside/**",
			"-protected-path", "verification_control=scripts/check.sh",
			"-protected-path", "prompts_and_policy=prompts/**",
			"-protected-path", "egress_and_trust=egress/**",
			"-protected-path", "materiality_rules=docs/plan.md",
			"-protected-path", "materiality_rules=docs/rule=x.md",
		), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		want := domain.ProtectedPathConfig{
			ExtraAutomationControlPatterns:   []string{".githooks/**"},
			ExtraReviewerInstructionPatterns: []string{"REVIEW.md"},
			ExtraGitMetadataPatterns:         []string{".gitmodules.d/**"},
			ExtraVerificationControlPatterns: []string{".freeside/**", "scripts/check.sh"},
			ExtraPromptsAndPolicyPatterns:    []string{"prompts/**"},
			ExtraEgressAndTrustPatterns:      []string{"egress/**"},
			ExtraMaterialityRulesPatterns:    []string{"docs/plan.md", "docs/rule=x.md"},
		}
		if got := onboardPolicy(cfg).ProtectedPaths; !reflect.DeepEqual(got, want) {
			t.Fatalf("policy ProtectedPaths = %+v, want %+v", got, want)
		}
	})
	for _, tt := range []struct {
		name  string
		value string
	}{
		{"unknown class", "verification_recipes=.freeside/**"},
		{"field-name class", "extra_verification_control_patterns=.freeside/**"},
		{"no equals sign", "verification_control"},
		{"empty pattern", "verification_control="},
		{"empty class", "=.freeside/**"},
		{"empty value", ""},
	} {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			_, err := parseOnboardConfig(append(slices.Clone(baseArgs), "-protected-path", tt.value), io.Discard)
			if err == nil {
				t.Fatalf("accepted -protected-path %q", tt.value)
			}
		})
	}
}

func TestOnboardRejectsNonCanonicalProtectedPathsBeforeStoreWork(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		patterns []string
	}{
		{"unsorted", []string{"scripts/check.sh", ".freeside/**"}},
		{"duplicate", []string{".freeside/**", ".freeside/**"}},
		{"absolute", []string{"/scripts/check.sh"}},
		{"dot segment", []string{"scripts/../check.sh"}},
		{"trailing slash", []string{"scripts/"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := []string{
				"example/repo",
				"-db", filepath.Join(t.TempDir(), "missing", "freeside.db"),
				"-state-dir", t.TempDir(),
				"-registration-id", "11",
				"-repository-id", "44",
				"-base-ref", "main",
				"-review-config-digest", "sha256:review",
				"-no-image", "-allowed-path", "src/**",
			}
			for _, pattern := range tt.patterns {
				args = append(args, "-protected-path", "verification_control="+pattern)
			}
			err := runOnboardCommand(t.Context(), args, io.Discard, io.Discard)
			if !errors.Is(err, domain.ErrPatternsNotCanonical) ||
				!strings.HasPrefix(err.Error(), "-protected-path: protected paths extra_verification_control_patterns") {
				t.Fatalf("runOnboardCommand error = %v, want the -protected-path validation error", err)
			}
		})
	}
}

func TestOnboardUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"-h"}, {"example/repo", "-h"}, {"-db", "/tmp/freeside.db", "-h"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var output bytes.Buffer
			err := runOnboardCommand(context.Background(), args, io.Discard, &output)
			if !errors.Is(err, flag.ErrHelp) {
				t.Fatalf("err = %v, want flag.ErrHelp", err)
			}
			for _, want := range []string{"Usage: freesided onboard <owner/name> [flags]", "-db", "-protected-path", "-candidate-automation-changes"} {
				if !strings.Contains(output.String(), want) {
					t.Fatalf("usage missing %q:\n%s", want, output.String())
				}
			}
		})
	}
}

func TestParseOnboardConfigRepositoryPosition(t *testing.T) {
	t.Parallel()
	flagArgs := []string{
		"-db", "/tmp/freeside.db",
		"-state-dir", "/tmp/freeside-state",
		"-registration-id", "11",
		"-repository-id", "44",
		"-base-ref", "main",
		"-review-config-digest", "sha256:review",
		"-no-image", "-allowed-path", "src/**",
	}
	t.Run("flags first matches repository first", func(t *testing.T) {
		repositoryFirst, err := parseOnboardConfig(append([]string{"example/repo"}, flagArgs...), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		flagsFirst, err := parseOnboardConfig(append(slices.Clone(flagArgs), "example/repo"), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if flagsFirst.Repository != "example/repo" || !reflect.DeepEqual(flagsFirst, repositoryFirst) {
			t.Fatalf("flags-first config = %+v, want %+v", flagsFirst, repositoryFirst)
		}
	})
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"no other arguments", []string{"-no-image"}},
		{"flags without a repository", flagArgs},
	} {
		t.Run("requires repository with "+tt.name, func(t *testing.T) {
			_, err := parseOnboardConfig(tt.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "repository owner/name is required") {
				t.Fatalf("err = %v, want the repository-required error", err)
			}
		})
	}
	t.Run("rejects a repository between flags", func(t *testing.T) {
		args := append(slices.Clone(flagArgs[:2]), "example/repo")
		_, err := parseOnboardConfig(append(args, flagArgs[2:]...), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "unexpected positional arguments") {
			t.Fatalf("err = %v, want unexpected positional arguments", err)
		}
	})
}

func TestParseOnboardConfigNoImage(t *testing.T) {
	t.Parallel()
	minimal := []string{
		"example/repo", "-db", "/tmp/freeside.db", "-no-image",
		"-review-config-digest", "sha256:review", "-allowed-path", "src/**",
	}
	cfg, err := parseOnboardConfig(minimal, io.Discard)
	if err != nil || cfg.Project != "repo" || !slices.Equal(cfg.AllowedPaths, []string{"src/**"}) ||
		cfg.StateDir != "" || cfg.RegistrationID != 0 || cfg.RepositoryID != 0 || cfg.BaseRef != "" {
		t.Fatalf("minimal config = %+v, %v; want defaults resolved later", cfg, err)
	}
	cfgExplicit, err := parseOnboardConfig(append(slices.Clone(minimal),
		"-state-dir", "/tmp/freeside-state", "-project", "project-x", "-allowed-path", "docs/**",
		"-repository-id", "44",
	), io.Discard)
	if err != nil || cfgExplicit.Project != "project-x" || !slices.Equal(cfgExplicit.AllowedPaths, []string{"src/**", "docs/**"}) {
		t.Fatalf("explicit config = %+v, %v", cfgExplicit, err)
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"match-everything allowed": {append(slices.Clone(minimal), "-allowed-path", "**"), "explicit declared paths"},
		"match-everything slash":   {append(slices.Clone(minimal), "-allowed-path", "**/*"), "explicit declared paths"},
		"image flag":               {append(slices.Clone(minimal), "-base-image", "example.invalid/agent@sha256:test"), "flag provided but not defined: -base-image"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseOnboardConfig(tc.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	withoutNoImage := slices.DeleteFunc(slices.Clone(minimal), func(arg string) bool { return arg == "-no-image" })
	for name, args := range map[string][]string{
		"no flag":         withoutNoImage,
		"image flags":     append(slices.Clone(withoutNoImage), "-base-image", "example.invalid/agent@sha256:test", "-registry", "example.invalid/team"),
		"-no-image=false": append(slices.Clone(withoutNoImage), "-no-image=false"),
	} {
		t.Run("retired image onboarding with "+name, func(t *testing.T) {
			if _, err := parseOnboardConfig(args, io.Discard); !errors.Is(err, operations.ErrImageOnboardingRetired) {
				t.Fatalf("err = %v, want %v", err, operations.ErrImageOnboardingRetired)
			}
		})
	}

	t.Run("resolver fills defaults and refuses missing repository-id or allowed-path", func(t *testing.T) {
		root := t.TempDir()
		stateDir := filepath.Join(root, "state")
		credsDir := filepath.Join(root, "credentials")
		for _, dir := range []string{stateDir, credsDir} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		st := storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{})
		lock, err := publish.AcquireAuthorityWriterLock(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lock.Close() })
		authority, err := publish.NewInstallationAuthorityStore(lock)
		if err != nil {
			t.Fatal(err)
		}
		if err := authority.InitializeDocument(t.Context()); err != nil {
			t.Fatal(err)
		}
		ks, err := publish.NewKeystore(lock, credsDir)
		if err != nil {
			t.Fatal(err)
		}
		app := publish.AppCredentials{
			Owner: "example", OwnerID: 42, Visibility: publish.AppVisibilityPublic,
			AppID: 91, Name: "Freeside", Slug: "freeside", ClientID: "Iv1.test", Key: setupTestKey(t),
		}
		if err := ks.SaveApp(app); err != nil {
			t.Fatal(err)
		}
		if err := authority.InitializeRegistration(t.Context(), app.Registration()); err != nil {
			t.Fatal(err)
		}
		if err := authority.UpdateDocument(t.Context(), func(doc *publish.InstallationAuthorityDocument) error {
			doc.Registrations[0].TrustedInstallations = []publish.TrustedInstallationRecord{{
				InstallationID: 777, Account: "Example", AccountID: 42, RepositoryIDs: []int64{44},
			}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		baseCfg, err := parseOnboardConfig([]string{
			"example/second", "-db", filepath.Join(root, "freeside.db"), "-state-dir", stateDir,
			"-no-image", "-review-config-digest", "sha256:review", "-allowed-path", "src/**",
		}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resolveNoImageConfig(t.Context(), st, authority, ks, baseCfg); err == nil ||
			!strings.Contains(err.Error(), "-repository-id is required") ||
			!strings.Contains(err.Error(), "gh api repos/example/second --jq .id") {
			t.Fatalf("missing repository-id err = %v", err)
		}

		withRepoID := baseCfg
		withRepoID.RepositoryID = 55
		resolved, err := resolveNoImageConfig(t.Context(), st, authority, ks, withRepoID)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.RegistrationID != 91 || resolved.Account != "Example" || resolved.AccountID != 42 ||
			resolved.InstallationID != 777 || resolved.Project != "second" {
			t.Fatalf("resolved = %+v", resolved)
		}

		noPaths := withRepoID
		noPaths.AllowedPaths = nil
		if _, err := resolveNoImageConfig(t.Context(), st, authority, ks, noPaths); err == nil ||
			!strings.Contains(err.Error(), "-allowed-path is required") || !strings.Contains(err.Error(), "src/**") {
			t.Fatalf("missing allowed-path err = %v", err)
		}

		if _, err := operations.BeginInstallation(t.Context(), authority, operations.InstallationIntentRequest{
			RegistrationID: 91, Account: "example", AccountID: 42, InstallationID: 777,
			RepositoryID: 55, ExpiresAt: time.Now().UTC().Add(time.Hour),
		}, time.Now); err != nil {
			t.Fatal(err)
		}
		resumeCfg := baseCfg
		resumeCfg.Resume = true
		resolvedResume, err := resolveNoImageConfig(t.Context(), st, authority, ks, resumeCfg)
		if err != nil || resolvedResume.RepositoryID != 55 || resolvedResume.InstallationID != 777 {
			t.Fatalf("resume resolved = %+v, %v", resolvedResume, err)
		}

		if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
			if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
				ProjectID: "second", Section: domain.ProjectSectionRepository,
				Value: json.RawMessage(`{"repo":"example/second","repository_id":55,"base_ref":"dev"}`),
				SetBy: "cli:test",
			}, time.Now().UTC()); err != nil {
				return err
			}
			_, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
				ProjectID: "second", Section: domain.ProjectSectionAllowedPaths,
				Value: json.RawMessage(`["cmd/**"]`), SetBy: "cli:test",
			}, time.Now().UTC())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		storedCfg := baseCfg
		storedCfg.AllowedPaths = nil
		resolvedStored, err := resolveNoImageConfig(t.Context(), st, authority, ks, storedCfg)
		if err != nil || resolvedStored.RepositoryID != 55 || resolvedStored.BaseRef != "dev" ||
			!slices.Equal(resolvedStored.AllowedPaths, []string{"cmd/**"}) {
			t.Fatalf("stored defaults resolved = %+v, %v", resolvedStored, err)
		}
	})
}

func TestWriteProjectSettingPassesTheSettingsGate(t *testing.T) {
	t.Parallel()
	setBy := settingsTestSetBy(t)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	binding := domain.RecipeBinding{
		Repository: "example/repo", RepositoryID: 44, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: domain.Digest("sha256:" + strings.Repeat("b", 64)),
	}
	write := func(binding domain.RecipeBinding) error {
		raw, err := json.Marshal(binding)
		if err != nil {
			return err
		}
		return st.Write(t.Context(), func(tx *store.WriteTx) error {
			return writeProjectSetting(t.Context(), tx, "project-x", domain.ProjectSectionRecipeBinding, raw)
		})
	}
	if err := write(binding); err != nil {
		t.Fatal(err)
	}
	var record domain.ProjectSettingsRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, err = tx.ProjectSettingsRecord(t.Context(), "project-x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := record.RecipeBinding(); err != nil || got == nil || *got != binding ||
		len(record.Sections) != 1 || record.Sections[0].SetBy != setBy {
		t.Fatalf("record = %+v (%v), want the binding set by %s", record, err, setBy)
	}
	binding.Repository = "-example/repo"
	if err := write(binding); !errors.Is(err, domain.ErrRecipeBindingInvalid) {
		t.Fatalf("write of a bad repository = %v, want %v", err, domain.ErrRecipeBindingInvalid)
	}
}

func TestOnboardStoreCanPassSubmitTopicKeyGate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "freeside.db")
	if err := os.Mkdir(filepath.Join(root, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := runOnboardCommand(t.Context(), []string{
		"example/repo",
		"-db", dbPath,
		"-state-dir", filepath.Join(root, "state"),
		"-credentials-dir", filepath.Join(root, "credentials"),
		"-registration-id", "11",
		"-repository-id", "44",
		"-base-ref", "main",
		"-review-config-digest", "sha256:review",
		"-no-image", "-allowed-path", "src/**",
	}, io.Discard, io.Discard)
	const want = "installation authority snapshot is unusable"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("runOnboardCommand error = %v, want %q", err, want)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("stat onboarded store: %v", err)
	}
	info, err := os.Stat(dbPath + topicKeySuffix)
	if err != nil {
		t.Fatalf("stat onboarded topic key: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() != sha256.Size {
		t.Fatalf("onboarded topic key mode/size = %v/%d, want regular 0600/%d", info.Mode(), info.Size(), sha256.Size)
	}
	key, err := loadOrCreateTopicKey(dbPath, true)
	if err != nil {
		t.Fatalf("submit topic-key gate: %v", err)
	}
	if len(key) != sha256.Size {
		t.Fatalf("topic key length = %d, want %d", len(key), sha256.Size)
	}
}

func TestOnboardRefusesOutOfOrder(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		hold func(t *testing.T, dbPath, stateDir string) io.Closer
		want string
	}{
		"the daemon holds the database": {
			hold: func(t *testing.T, dbPath, _ string) io.Closer {
				lock, err := daemonlock.Acquire(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				return lock
			},
			want: "stop the daemon first",
		},
		"something holds the writer lock": {
			hold: func(t *testing.T, _, stateDir string) io.Closer {
				lock, err := publish.AcquireAuthorityWriterLock(stateDir)
				if err != nil {
					t.Fatal(err)
				}
				return lock
			},
			want: "freesided execution pause",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dbPath, stateDir := filepath.Join(root, "freeside.db"), filepath.Join(root, "state")
			if err := os.Mkdir(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			st, _, err := openStoreWithTopicKey(t.Context(), dbPath, store.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			locks := []func() (io.Closer, error){
				func() (io.Closer, error) { return daemonlock.Acquire(dbPath) },
				func() (io.Closer, error) { return publish.AcquireAuthorityWriterLock(stateDir) },
			}
			for _, acquire := range locks {
				lock, err := acquire()
				if err != nil {
					t.Fatal(err)
				}
				if err := lock.Close(); err != nil {
					t.Fatal(err)
				}
			}
			held := tc.hold(t, dbPath, stateDir)
			t.Cleanup(func() { _ = held.Close() })
			before := treeDigests(t, root)
			err = runOnboardCommand(t.Context(), []string{
				"example/repo",
				"-db", dbPath, "-state-dir", stateDir, "-credentials-dir", filepath.Join(root, "credentials"),
				"-registration-id", "11", "-repository-id", "44",
				"-base-ref", "main",
				"-review-config-digest", "sha256:review", "-no-image", "-allowed-path", "src/**",
			}, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runOnboardCommand error = %v, want a refusal naming %q", err, tc.want)
			}
			if after := treeDigests(t, root); !maps.Equal(before, after) {
				t.Fatalf("the refused onboard changed files:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func treeDigests(t *testing.T, root string) map[string][sha256.Size]byte {
	t.Helper()
	digests := map[string][sha256.Size]byte{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: test-owned path
		digests[path] = sha256.Sum256(body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return digests
}

func TestOnboardRejectsInvalidPolicyFlagsBeforeStoreWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ flag, want string }{
		{"-commit-plan", "-commit-plan \"bogus\" is invalid; valid values: [single_commit plan_preferred]"},
		{"-candidate-automation-changes", "-candidate-automation-changes \"bogus\" is invalid; valid values: [block advisory]"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			t.Parallel()
			err := runOnboardCommand(t.Context(), []string{
				"example/repo",
				"-db", filepath.Join(t.TempDir(), "missing", "freeside.db"),
				"-state-dir", t.TempDir(),
				"-registration-id", "11",
				"-repository-id", "44",
				"-base-ref", "main",
				"-review-config-digest", "sha256:review",
				"-no-image", "-allowed-path", "src/**",
				tc.flag, "bogus",
			}, io.Discard, io.Discard)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("runOnboardCommand error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParseOnboardConfigAutomationChanges(t *testing.T) {
	t.Parallel()
	baseArgs := []string{
		"example/repo",
		"-db", "/tmp/freeside.db",
		"-state-dir", "/tmp/freeside-state",
		"-registration-id", "11",
		"-repository-id", "44",
		"-base-ref", "main",
		"-review-config-digest", "sha256:review",
		"-no-image", "-allowed-path", "src/**",
	}
	for _, tc := range []struct {
		name string
		args []string
		want domain.AutomationChangePolicy
	}{
		{"default", nil, domain.AutomationChangesBlocked},
		{"block", []string{"-candidate-automation-changes", "block"}, domain.AutomationChangesBlocked},
		{"advisory", []string{"-candidate-automation-changes", "advisory"}, domain.AutomationChangesAdvisory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := parseOnboardConfig(append(slices.Clone(baseArgs), tc.args...), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if got := onboardPolicy(cfg).CandidateAutomationChanges; got != tc.want {
				t.Fatalf("CandidateAutomationChanges = %q, want %q", got, tc.want)
			}
		})
	}
}

type installationAuthorityFixtures map[int64]publish.InstallationAuthority

func (f installationAuthorityFixtures) InstallationAuthority(
	_ context.Context, registrationID int64,
) (publish.InstallationAuthority, error) {
	authority, ok := f[registrationID]
	if !ok {
		return publish.InstallationAuthority{}, errors.New("missing registration fixture")
	}
	return authority, nil
}

func TestTrustedInstallationChecksEveryLocalRegistration(t *testing.T) {
	t.Parallel()
	const repositoryID int64 = 44
	trusted := func(registrationID, installationID int64) publish.InstallationAuthority {
		return publish.InstallationAuthority{
			TrustedInstallations: []publish.TrustedInstallation{{
				RegistrationID: registrationID, InstallationID: installationID,
				Account: "example", AccountID: 33,
				RepositoryIDs: []int64{repositoryID},
			}},
		}
	}
	for _, tc := range []struct {
		name        string
		authorities installationAuthorityFixtures
		selected    int64
		want        *publish.TrustedInstallation
		wantErr     error
	}{
		{
			name: "selected registration owns repository",
			authorities: installationAuthorityFixtures{
				11: trusted(11, 21),
				12: {TrustedInstallations: []publish.TrustedInstallation{}},
			},
			selected: 11,
			want: &publish.TrustedInstallation{
				RegistrationID: 11, InstallationID: 21,
				Account: "example", AccountID: 33,
				RepositoryIDs: []int64{repositoryID},
			},
		},
		{
			name: "different registration already owns repository",
			authorities: installationAuthorityFixtures{
				11: {TrustedInstallations: []publish.TrustedInstallation{}},
				12: trusted(12, 22),
			},
			selected: 11, wantErr: publish.ErrAmbiguousInstallation,
		},
		{
			name: "multiple registrations already own repository",
			authorities: installationAuthorityFixtures{
				11: trusted(11, 21),
				12: trusted(12, 22),
			},
			selected: 11, wantErr: publish.ErrAmbiguousInstallation,
		},
		{
			name: "repository is not yet trusted",
			authorities: installationAuthorityFixtures{
				11: {TrustedInstallations: []publish.TrustedInstallation{}},
				12: {TrustedInstallations: []publish.TrustedInstallation{}},
			},
			selected: 11,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := trustedInstallation(
				t.Context(), tc.authorities, []int64{11, 12},
				tc.selected, repositoryID,
			)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("trustedInstallation error = %v, want %v", err, tc.wantErr)
			}
			if tc.want == nil {
				if got != nil {
					t.Fatalf("trustedInstallation = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.RegistrationID != tc.want.RegistrationID ||
				got.InstallationID != tc.want.InstallationID {
				t.Fatalf("trustedInstallation = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseExternalReviewerKeepsSeparatorsInTheLogin(t *testing.T) {
	t.Parallel()
	reviewer, err := parseExternalReviewer("github:41:we:ird=bot=drive_round")
	if err != nil {
		t.Fatal(err)
	}
	if reviewer.AccountID != 41 || reviewer.Login != "we:ird=bot" || reviewer.Authority != domain.ExternalReviewDriveRound {
		t.Fatalf("reviewer = %+v, want account 41, login we:ird=bot, drive_round", reviewer)
	}
}

func TestProtectedPathClassesNameTheirConfigFields(t *testing.T) {
	t.Parallel()
	for class := range strings.SplitSeq(protectedPathClasses, ", ") {
		var paths protectedPathList
		if err := paths.Set(class + "=docs/**"); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(domain.ProtectedPathConfig(paths))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string][]string
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if got := fields["extra_"+class+"_patterns"]; !slices.Equal(got, []string{"docs/**"}) {
			t.Errorf("class %s set %s, want extra_%s_patterns", class, encoded, class)
		}
	}
}
