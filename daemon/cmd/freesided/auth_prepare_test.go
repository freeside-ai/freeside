package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type authPrepareFixture struct {
	db, out, checkout string
	settings          map[string]any
	deps              authPrepareDeps
}

func newAuthPrepareFixture(t *testing.T) *authPrepareFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &authPrepareFixture{
		db: filepath.Join(base, "daemon", "freeside.db"), out: filepath.Join(base, "prepare"),
		checkout: filepath.Join(base, "agent-tree"), settings: deputySettingsFixture(t),
	}
	for _, dir := range []string{filepath.Dir(f.db), filepath.Join(base, "review"), f.checkout} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seedTemplateStore(t, f.db)
	deputyTestGit(t, f.checkout, "init", "-q")
	deputyTestGit(t, f.checkout, "commit", "-q", "--allow-empty", "-m", "empty")

	prompts, _ := promptPackagesFixture(t)
	f.settings["prompts"].(map[string]any)["prompt_package"] = prompts.PromptPackageFile
	f.settings["prompts"].(map[string]any)["specification_prompt_package"] = prompts.SpecificationPromptPackageFile
	f.settings["prompts"].(map[string]any)["remediation_prompt_package"] = prompts.RemediationPromptPackageFile
	tree := f.settings["agent_tree"].(map[string]any)
	tree["checkout"], tree["commit"] = f.checkout, deputyTestGit(t, f.checkout, "rev-parse", "HEAD")
	tree["review_harness"], tree["review_auth_identity"] = string(domain.HarnessClientClaudeCode), tree["auth_identity"]
	review := f.settings["review"].(map[string]any)
	review["input_root"] = filepath.Join(base, "review")
	review["auth_snapshot"] = filepath.Join(base, "review", "setup-token")
	review["auth_mode"], review["model"] = string(runnerio.CodexAuthSetupToken), "claude-review-fixture-1"
	if err := os.WriteFile(review["auth_snapshot"].(string), []byte("fixture-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.deps = authPrepareDeps{
		adopt: authAdoptDeps{
			observeVolume: func(string, string) func(context.Context, string) (domain.Digest, error) {
				return func(_ context.Context, volume string) (domain.Digest, error) {
					return domain.Digest(contentaddr.Sum([]byte("tree of " + volume))), nil
				}
			},
			now: func() time.Time { return time.Now().UTC() },
		},
		inspectImage: func(context.Context, string) error { return nil },
	}
	return f
}

func (f *authPrepareFixture) settingsFile(t *testing.T) string {
	t.Helper()
	path, _ := writeDeputySettings(t, f.settings, 0o600)
	return path
}

func (f *authPrepareFixture) run(t *testing.T) (authPrepareResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := runAuthPrepareCommand(t.Context(), []string{
		"-db", f.db, "-settings", f.settingsFile(t), "-out", f.out,
	}, &stdout, io.Discard, f.deps)
	var result authPrepareResult
	if err == nil {
		if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
			t.Fatalf("auth prepare stdout %q: %v", stdout.String(), decodeErr)
		}
	}
	return result, err
}

func (f *authPrepareFixture) commitPatch(t *testing.T, patch string) {
	t.Helper()
	deputyTestGit(t, f.checkout, "apply", patch)
	deputyTestGit(t, f.checkout, "add", ".")
	deputyTestGit(t, f.checkout, "commit", "-q", "-m", "agent tree")
	f.settings["agent_tree"].(map[string]any)["commit"] = deputyTestGit(t, f.checkout, "rev-parse", "HEAD")
}

func TestAuthPrepareTakesAFreshStoreToItsDigestAndThenChangesNothing(t *testing.T) {
	t.Parallel()
	f := newAuthPrepareFixture(t)
	first, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if first.AgentTreeMatches || first.ReviewConfigurationDigest != "" ||
		!reflect.DeepEqual(first.RecordedIdentities, []domain.AuthIdentityID{"claude-1"}) {
		t.Fatalf("uncommitted tree: %+v, want the writer identity, a mismatch, and no digest", first)
	}
	identities := runAuthListForTest(t, f.db).Identities
	if len(identities) != 1 || identities[0].MaxParallelExecutions != domain.UnlimitedLaunches || identities[0].MaxCallsPerSite != 1 {
		t.Fatalf("fresh writer limits: %+v", identities)
	}
	if info, err := os.Stat(first.Patch); err != nil || info.Size() == 0 || filepath.Dir(first.Patch) != f.out {
		t.Fatalf("patch %s under %s: %v", first.Patch, f.out, err)
	}
	if scratch, _ := filepath.Glob(filepath.Join(f.out, "agent-tree-scratch-*")); len(scratch) != 0 {
		t.Fatalf("auth prepare left its scratch repository: %v", scratch)
	}
	f.commitPatch(t, first.Patch)

	second, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if !second.AgentTreeMatches || !contentaddr.Valid(string(second.ReviewConfigurationDigest)) {
		t.Fatalf("committed tree: %+v, want a match and a digest", second)
	}
	listed := runAuthListRawForTest(t, f.db)
	third, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(third, second) || runAuthListRawForTest(t, f.db) != listed {
		t.Fatalf("a run on a prepared store changed something: %+v after %+v", third, second)
	}
}

func TestAuthPrepareRefusesADatabaseADaemonHolds(t *testing.T) {
	t.Parallel()
	f := newAuthPrepareFixture(t)
	lock, err := daemonlock.Acquire(f.db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if _, err := f.run(t); err == nil || !strings.Contains(err.Error(), "stop the daemon first") {
		t.Fatalf("held database: %v, want the stop-the-daemon refusal", err)
	}
	if _, err := os.Stat(filepath.Join(f.out, "agent-tree.patch")); err == nil {
		t.Fatal("a refused run adopted the tree")
	}
}

func TestAuthPrepareDigestIsTheOneProdsStartRequires(t *testing.T) {
	t.Parallel()
	f := newAuthPrepareFixture(t)
	first, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	f.commitPatch(t, first.Patch)
	settingsPath := f.settingsFile(t)
	var stdout bytes.Buffer
	if err := runAuthPrepareCommand(t.Context(), []string{"-db", f.db, "-settings", settingsPath, "-out", f.out},
		&stdout, io.Discard, f.deps); err != nil {
		t.Fatal(err)
	}
	var prepared authPrepareResult
	if err := json.Unmarshal(stdout.Bytes(), &prepared); err != nil {
		t.Fatal(err)
	}
	if err := runSettingsImportCommand(t.Context(), []string{
		"import", "-db", f.db, "-settings", settingsPath, "-container-bin", "/usr/bin/container",
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("settings import: %v", err)
	}

	ctx := t.Context()
	var digest domain.Digest
	if err := withDeputyTestStore(ctx, f.db, func(st *store.Store) error {
		run, err := daemoncompose.LoadRunSettings(ctx, st, domain.ProjectID(
			f.settings["repository"].(map[string]any)["project"].(string)))
		if err != nil {
			return err
		}
		launch := storedExecution(t.TempDir(), t.TempDir(), "127.0.0.1:7340", slog.New(slog.DiscardHandler)).Launch
		cfg := daemoncompose.NewClaudeDriverConfig(run, launch)
		agents, err := daemoncompose.LoadAgentSelection(ctx, cfg)
		if err != nil {
			return err
		}
		if cfg, err = daemoncompose.ResolveReviewSelection(ctx, st, agents.Tree, cfg, time.Now().UTC()); err != nil {
			return err
		}
		digest, err = daemoncompose.ClaudeReviewConfigurationDigest(cfg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if digest != prepared.ReviewConfigurationDigest {
		t.Fatalf("prod's start requires %s, auth prepare printed %s", digest, prepared.ReviewConfigurationDigest)
	}
}

func TestAuthPrepareRefusesAMissingDatabaseWithoutCreatingIt(t *testing.T) {
	t.Parallel()
	f := newAuthPrepareFixture(t)
	f.db = filepath.Join(filepath.Dir(f.db), "freesde.db")
	if _, err := f.run(t); err == nil || !strings.Contains(err.Error(), "-db") {
		t.Fatalf("missing database: %v, want the -db refusal", err)
	}
	if _, err := os.Stat(f.db); !os.IsNotExist(err) {
		t.Fatalf("a refused run created %s: %v", f.db, err)
	}
}

func TestAuthPrepareCreatesAMissingDatabaseWithCreateFlag(t *testing.T) {
	t.Parallel()
	f := newAuthPrepareFixture(t)
	f.db = filepath.Join(filepath.Dir(f.db), "fresh.db")
	var stdout bytes.Buffer
	err := runAuthPrepareCommand(t.Context(), []string{
		"-db", f.db, "-create", "-settings", f.settingsFile(t), "-out", f.out,
	}, &stdout, io.Discard, f.deps)
	if err != nil {
		t.Fatalf("auth prepare -create: %v", err)
	}
	if _, err := os.Stat(f.db); err != nil {
		t.Fatalf("database %s not created: %v", f.db, err)
	}
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = runAuthPrepareCommand(t.Context(), []string{
		"-db", filepath.Join(notDir, "fresh.db"), "-create", "-settings", f.settingsFile(t), "-out", f.out,
	}, &stdout, io.Discard, f.deps)
	if err == nil || !strings.Contains(err.Error(), notDir) || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("auth prepare -create with non-directory parent: %v, want error naming %s", err, notDir)
	}
	missingParent := filepath.Join(t.TempDir(), "missing")
	err = runAuthPrepareCommand(t.Context(), []string{
		"-db", filepath.Join(missingParent, "fresh.db"), "-create", "-settings", f.settingsFile(t), "-out", f.out,
	}, &stdout, io.Discard, f.deps)
	if err == nil || !strings.Contains(err.Error(), missingParent) {
		t.Fatalf("auth prepare -create with missing parent: %v, want error naming %s", err, missingParent)
	}
}
