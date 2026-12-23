package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type cordonedInstallation struct {
	prod         storedProdFixture
	adopt        *authAdoptFixture
	instructions string
	tokens       *claudetoken.Store
}

const cordonedInstallationContainer = "/nonexistent/freeside-test/container"

func newCordonedInstallation(t *testing.T) cordonedInstallation {
	t.Helper()
	adopt := newAuthAdoptFixture(t)
	_, patch, err := adopt.run(t, adopt.args())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	checkout, commit := commitAdoptedPatch(t, patch)
	root := filepath.Dir(adopt.dbPath)
	f := cordonedInstallation{
		adopt: adopt, instructions: filepath.Join(root, "review-instructions.md"),
		prod: storedProdFixture{
			root: root, dbPath: adopt.dbPath, appState: filepath.Join(root, "daemon"), leaseRoot: t.TempDir(),
			logger: slog.New(slog.NewTextHandler(t.Output(), nil)),
		},
	}
	for _, dir := range []string{f.prod.appState, filepath.Join(root, "credentials")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	vendor := filepath.Join(root, "vendor.md")
	for path, body := range map[string]string{f.instructions: "Review with care.\n", vendor: "Work with care.\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seedRoot := emptyAdoptRepo(t)
	if err := os.WriteFile(filepath.Join(seedRoot, "README.md"), []byte("seed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitForAdoptTest(t, seedRoot, nil, "add", "README.md")
	gitForAdoptTest(t, seedRoot, nil, "commit", "-q", "-m", "seed")

	if f.tokens, err = claudetoken.Open(daemoncompose.ClaudeTokenStoreDir(f.prod.appState)); err != nil {
		t.Fatal(err)
	}
	f.writeHostToken(t)

	prompts, _ := promptPackagesFixture(t)
	digest := "sha256:" + strings.Repeat("b", 64)
	quote := func(value any) string {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	f.settings(t, map[domain.InstanceSettingsSection]string{
		domain.InstanceSectionHostTools: quote(domain.HostToolsSettings{Container: cordonedInstallationContainer}),
		domain.InstanceSectionImages: fmt.Sprintf(`{"exporter":"registry.local/exporter@%[1]s","review":"registry.local/review@%[1]s","agent_base":"registry.local/base@%[1]s"}`,
			digest),
		domain.InstanceSectionSeedRoot: quote(seedRoot),
		domain.InstanceSectionPrompts: quote(map[string]string{
			"prompt_package":               prompts.PromptPackageFile,
			"specification_prompt_package": prompts.SpecificationPromptPackageFile,
			"remediation_prompt_package":   prompts.RemediationPromptPackageFile,
			"vendor_instructions":          vendor,
		}),
		domain.InstanceSectionAgentTree: quote(map[string]string{"checkout": checkout, "commit": commit}),
		domain.InstanceSectionReview: quote(map[string]string{
			"input_root": adopt.storeRoot, "auth_mode": string(runnerio.CodexAuthSubscription),
			"auth_snapshot": adopt.storePath, "instructions": f.instructions,
		}),
		domain.InstanceSectionTimeouts:  `{"writer_stop":"20m","writer_stall":"0s"}`,
		domain.InstanceSectionBuild:     `{"proxy":"","base_build_ref":"","dns":[]}`,
		domain.InstanceSectionExecution: `{"enabled":true}`,
		domain.InstanceSectionCordon: quote(domain.CordonSettings{
			AgentCLI: "/opt/freeside-test/claude", AgentCLISHA256: strings.Repeat("1", 64),
			Projects: filepath.Join(root, "projects"),
			CodexCLI: "/opt/freeside-test/codex", CodexCLISHA256: strings.Repeat("2", 64),
		}),
	}, map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository:     `{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`,
		domain.ProjectSectionAllowedPaths:   `["src/**"]`,
		domain.ProjectSectionApprovedRecipe: quote(digest),
		domain.ProjectSectionRecipeBinding: fmt.Sprintf(
			`{"repository":"acme/widgets","repository_id":42,"commit_sha":%q,"recipe_digest":%q}`,
			strings.Repeat("c", 40), digest),
		domain.ProjectSectionEnabled: `{"enabled":true}`,
	})
	return f
}

func (f cordonedInstallation) writeHostToken(t *testing.T) {
	t.Helper()
	if err := f.tokens.Write(adoptClaudeVolume, []byte(authAddTestToken), []domain.Digest{
		domain.Digest(contentaddr.Sum([]byte("tree of " + adoptClaudeVolume))),
	}); err != nil {
		t.Fatal(err)
	}
}

func (f cordonedInstallation) settings(
	t *testing.T, instance map[domain.InstanceSettingsSection]string, project map[domain.ProjectSettingsSection]string,
) {
	t.Helper()
	now := time.Now().UTC()
	f.write(t, func(tx *store.WriteTx) error {
		for section, value := range instance {
			if _, err := tx.AppendInstanceSettingsRevision(t.Context(), domain.InstanceSettingsInput{
				Section: section, Value: json.RawMessage(value), SetBy: "cli:test",
			}, now); err != nil {
				return fmt.Errorf("%s: %w", section, err)
			}
		}
		for section, value := range project {
			if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
				ProjectID: "project-widgets", Section: section, Value: json.RawMessage(value), SetBy: "cli:test",
			}, now); err != nil {
				return fmt.Errorf("%s: %w", section, err)
			}
		}
		return nil
	})
}

func (f cordonedInstallation) write(t *testing.T, fn func(*store.WriteTx) error) {
	t.Helper()
	f.adopt.withStore(t, func(st *store.Store) {
		if err := st.Write(t.Context(), fn); err != nil {
			t.Fatal(err)
		}
	})
}

func (f cordonedInstallation) moveProject(t *testing.T) {
	t.Helper()
	movedAt := time.Now().UTC()
	f.write(t, func(tx *store.WriteTx) error {
		return tx.RecordProjectCordonedMode(t.Context(), domain.ProjectCordonedMode{
			ProjectID: "project-widgets", MovedAt: &movedAt,
		})
	})
}

func (f cordonedInstallation) reviewConfiguration() daemoncompose.ClaudeDriverConfig {
	cfg := daemoncompose.ClaudeDriverConfig{
		OperatingMode: domain.ModeUnattended, ReviewInputRoot: f.adopt.storeRoot,
		ReviewAuthMode:       runnerio.CodexAuthSubscription,
		ReviewProvider:       mustRoutedReviewProvider(domain.HarnessClientCodexCLI),
		ReviewAuthIdentityID: "codex-review", ReviewCostOwner: "review-operator",
		ReviewModel: "gpt-fixture-1", ReviewReasoningEffort: "high",
		ReviewWorkspaceSizeMB: unattendedReviewWorkspaceSizeMB,
		ExporterImage:         "registry.local/exporter@sha256:" + strings.Repeat("b", 64),
		ReviewImage:           "registry.local/review@sha256:" + strings.Repeat("b", 64),
	}
	cfg.Cordon.CodexCLI, cfg.Cordon.CodexCLISHA256 = "/opt/freeside-test/codex", strings.Repeat("2", 64)
	return cfg
}

func (f cordonedInstallation) approve(t *testing.T, cfg daemoncompose.ClaudeDriverConfig) {
	t.Helper()
	f.approveRepository(t, cfg, "acme/widgets", 42)
}

func (f cordonedInstallation) approveRepository(
	t *testing.T, cfg daemoncompose.ClaudeDriverConfig, repo string, repositoryID int64,
) {
	t.Helper()
	digest, err := daemoncompose.ClaudeReviewConfigurationDigest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.approveDigest(t, digest, repo, repositoryID)
}

func (f cordonedInstallation) approveDigest(t *testing.T, digest domain.Digest, repo string, repositoryID int64) {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: digest},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.adopt.withStore(t, func(st *store.Store) {
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			if err := tx.RecordInactiveTrustProfile(t.Context(), profile, now); err != nil {
				return err
			}
			return tx.ActivateTrustProfile(t.Context(), profile.Repo, profile.ProfileDigest, now)
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestInstalledDaemonStartsACordonedCodexReviewerWithoutContainers(t *testing.T) {
	t.Parallel()
	const pastTheHostChecks = "no GitHub App credentials"
	for _, tc := range []struct {
		name, code, want string
		change           func(*testing.T, cordonedInstallation)
	}{
		{name: "entirely cordoned", code: "composition_failed", want: pastTheHostChecks},
		{
			name: "only the container reviewer is approved", code: "composition_failed",
			want: domain.ErrReviewConfigurationUnapproved.Error(),
			change: func(t *testing.T, f cordonedInstallation) {
				warded := f.reviewConfiguration()
				warded.Cordon.CodexCLI, warded.Cordon.CodexCLISHA256 = "", ""
				f.approve(t, warded)
			},
		},
		{
			name: "another CLI build is approved", code: "composition_failed",
			want: domain.ErrReviewConfigurationUnapproved.Error(),
			change: func(t *testing.T, f cordonedInstallation) {
				other := f.reviewConfiguration()
				other.Cordon.CodexCLISHA256 = strings.Repeat("3", 64)
				f.approve(t, other)
			},
		},
		{
			name: "no host token", code: "composition_failed", want: pastTheHostChecks,
			change: func(t *testing.T, f cordonedInstallation) {
				if err := os.RemoveAll(daemoncompose.ClaudeTokenStoreDir(f.prod.appState)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "a reviewer that can't run under the cordon", code: "composition_failed", want: pastTheHostChecks,
			change: func(t *testing.T, f cordonedInstallation) {
				f.settings(t, map[domain.InstanceSettingsSection]string{
					domain.InstanceSectionCordon: fmt.Sprintf(`{"agent_cli":"/opt/freeside-test/claude","agent_cli_sha256":%q,"projects":%q}`,
						strings.Repeat("1", 64), filepath.Join(f.prod.root, "projects")),
				}, nil)
				warded := f.reviewConfiguration()
				warded.Cordon.CodexCLI, warded.Cordon.CodexCLISHA256 = "", ""
				f.approve(t, warded)
			},
		},
		{
			name: "an interrupted ward proof", code: "host_check_failed", want: "ward_work_left: the interrupted ward proof proof-left",
			change: func(t *testing.T, f cordonedInstallation) {
				if err := os.MkdirAll(filepath.Join(f.prod.appState, "adapter-conformance", "proof-left"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "review instructions that are a directory", code: "host_check_failed", want: "review_instructions",
			change: func(t *testing.T, f cordonedInstallation) {
				if err := os.Remove(f.instructions); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.instructions, 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCordonedInstallation(t)
			f.moveProject(t)
			f.approve(t, f.reviewConfiguration())
			if tc.change != nil {
				tc.change(t, f)
			}
			if reason := executionCard(t, f.prod.start(t), tc.code); !strings.Contains(reason, tc.want) {
				t.Fatalf("card %q, want %q", reason, tc.want)
			}
		})
	}
	t.Run("a project not yet moved", func(t *testing.T) {
		t.Parallel()
		f := newCordonedInstallation(t)
		f.approve(t, f.reviewConfiguration())
		if reason := executionCard(t, f.prod.start(t), "composition_failed"); !strings.Contains(reason, pastTheHostChecks) {
			t.Fatalf("card %q, want %q", reason, pastTheHostChecks)
		}
	})
}

func TestAnAutomaticCodexUpdateWaitsForItsOwnReviewApproval(t *testing.T) {
	t.Parallel()
	f := newCordonedInstallation(t)
	f.approve(t, f.reviewConfiguration())
	f.adopt.withStore(t, func(st *store.Store) {
		confirm := daemoncompose.StoredCodexPinApproval(st, []domain.ProjectID{"project-widgets"}, daemoncompose.RunLaunch{
			StateDir: f.prod.appState, OperatingMode: domain.ModeUnattended, ReviewWorkspaceSizeMB: unattendedReviewWorkspaceSizeMB,
		}, time.Now)
		approved := domain.CordonPin{Path: "/opt/freeside-test/codex", SHA256: strings.Repeat("2", 64)}
		if err := confirm(t.Context(), approved); err != nil {
			t.Fatalf("the approved build = %v", err)
		}
		newer := domain.CordonPin{Path: "/opt/freeside-test/codex-next", SHA256: strings.Repeat("3", 64)}
		if err := confirm(t.Context(), newer); !errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
			t.Fatalf("a newer build = %v, want %v", err, domain.ErrReviewConfigurationUnapproved)
		}
	})
}
