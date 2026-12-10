package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	fakeforge "github.com/freeside-ai/freeside/daemon/internal/exec/fake/forge"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	scenarioRepo                 = "freeside-scenario/scenario"
	scenarioRepositoryID         = int64(1)
	ScenarioProjectID            = domain.ProjectID("project-scenario")
	scenarioBaseRef              = "main"
	ScenarioIdentityID           = domain.AuthIdentityID("auth-scenario")
	ScenarioAccountBinding       = "acct-scenario"
	ScenarioEnrollmentID         = domain.ClientEnrollmentID("auth-scenario/claude_code")
	scenarioSecondIdentityID     = domain.AuthIdentityID("auth-scenario-second")
	scenarioSecondAccountBinding = "acct-scenario-second"
	scenarioSecondEnrollmentID   = domain.ClientEnrollmentID("auth-scenario-second/claude_code")
	scenarioForgeToken           = "scenario-token"
)

type ScenarioSubscription struct {
	Identity   domain.AuthIdentity
	Enrollment domain.ClientEnrollment
}

func newScenarioSubscription(
	id domain.AuthIdentityID, enrollment domain.ClientEnrollmentID, account string,
) ScenarioSubscription {
	return ScenarioSubscription{
		Identity: domain.AuthIdentity{
			ID: id, Provider: domain.AuthProviderClaude, AccountBinding: account,
			AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: string(id) + "-credentials", RefreshStrategy: domain.RefreshOnDemand,
			},
		},
		Enrollment: domain.ClientEnrollment{
			ID: enrollment, AuthIdentityID: id,
			HarnessClient: domain.HarnessClientClaudeCode, Route: "anthropic-subscription",
			AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshOnDemand, AccountBinding: account,
		},
	}
}

func (s Scenario) Subscriptions() []ScenarioSubscription {
	subscriptions := []ScenarioSubscription{
		newScenarioSubscription(ScenarioIdentityID, ScenarioEnrollmentID, ScenarioAccountBinding),
	}
	if s.SecondSubscription {
		subscriptions = append(subscriptions, newScenarioSubscription(
			scenarioSecondIdentityID, scenarioSecondEnrollmentID, scenarioSecondAccountBinding))
	}
	return subscriptions
}

var ScenarioRecipe = []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`)

var scenarioCommitAuthor = engine.ProductionCommitAuthor{AppSlug: "freeside-scenario", BotUserID: 1}

type scenarioWorld struct {
	Dir      string
	Projects []scenarioProjectWorld
	Backend  fake.RunnerBackend
	Cordon   *fake.RunnerBackend
}

type scenarioProjectWorld struct {
	ScenarioProject
	Dir     string
	BaseDir string
	BaseSHA string
	Image   domain.ProjectImage
	Profile domain.AutomationTrustProfile
	Audit   domain.WorkflowAudit
}

func (w scenarioWorld) project(id domain.ProjectID) (scenarioProjectWorld, error) {
	for _, project := range w.Projects {
		if project.ID == id {
			return project, nil
		}
	}
	return scenarioProjectWorld{}, fmt.Errorf("the scenario serves no project %q", id)
}

func (p scenarioProjectWorld) forgeToken() string {
	return scenarioForgeToken + "-" + string(p.ID)
}

func (w scenarioWorld) repository(id int64) (scenarioProjectWorld, error) {
	for _, project := range w.Projects {
		if project.RepositoryID == id {
			return project, nil
		}
	}
	return scenarioProjectWorld{}, fmt.Errorf("the scenario serves no repository %d", id)
}

func (w scenarioWorld) image(base domain.BaseRevision) (domain.ImageRef, error) {
	project, err := w.repository(base.RepositoryID)
	return project.Image.ImageRef, err
}

func (w scenarioWorld) recipe(image domain.ProjectImage) ([]byte, error) {
	for _, project := range w.Projects {
		if project.Image.ID == image.ID {
			return project.Recipe, nil
		}
	}
	return nil, fmt.Errorf("the scenario seeded no image %s", image.ImageRef)
}

func (w scenarioWorld) authority(
	_ context.Context, _ *store.ReadTx, id domain.ProjectID,
) (engine.ProjectAuthority, error) {
	project, err := w.project(id)
	if err != nil {
		return engine.ProjectAuthority{}, errors.Join(engine.ErrProjectSettingsRefused, err)
	}
	mode := domain.ExecutionModeWard
	if w.Cordon != nil {
		mode = domain.ExecutionModeCordoned
	}
	return engine.ProjectAuthority{
		ProjectID: project.ID, Repo: project.Repo, RepositoryID: project.RepositoryID, BaseRef: scenarioBaseRef,
		ApprovedRecipe: verify.RecipeDigest(project.Recipe),
		ExecutionMode:  &mode,
	}, nil
}

func seedScenario(
	ctx context.Context, st *store.Store, dbPath string, sc Scenario, lineupRevision domain.Digest, now time.Time,
) (scenarioWorld, error) {
	world := scenarioWorld{Dir: filepath.Join(filepath.Dir(dbPath), "scenario")}
	ceiling, ok := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if !ok {
		return scenarioWorld{}, errors.New("seed scenario: fresh-vm backend class has no capability ceiling")
	}
	world.Backend = fake.RunnerBackend{
		BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff),
		Caps:        exec.NewCapabilitySet(ceiling...),
	}
	if sc.LiveWriter {
		world.Cordon = &fake.RunnerBackend{
			BackendName: string(domain.BackendCordonedHostProcess),
			Caps:        exec.NewCapabilitySet(domain.CordonedCapabilities()...),
		}
	}
	for i, project := range sc.Projects() {
		seeded, err := seedScenarioProject(project, world.Dir, i, now)
		if err != nil {
			return scenarioWorld{}, fmt.Errorf("seed scenario project %s: %w", project.ID, err)
		}
		world.Projects = append(world.Projects, seeded)
	}
	if err := seedScenarioRecords(ctx, st, sc, world, ceiling, lineupRevision, now); err != nil {
		return scenarioWorld{}, err
	}
	for _, project := range world.Projects {
		if err := writeScenarioSubmission(project.Dir, sc, project.ScenarioProject); err != nil {
			return scenarioWorld{}, fmt.Errorf("write scenario submission: %w", err)
		}
	}
	return world, nil
}

func seedScenarioProject(
	project ScenarioProject, scenarioDir string, index int, now time.Time,
) (scenarioProjectWorld, error) {
	world := scenarioProjectWorld{ScenarioProject: project, Dir: project.Dir(scenarioDir)}
	world.BaseDir = filepath.Join(world.Dir, "repository")
	baseSHA, err := seedScenarioRepository(world.BaseDir, project.BaseFiles)
	if err != nil {
		return scenarioProjectWorld{}, fmt.Errorf("repository: %w", err)
	}
	world.BaseSHA = baseSHA
	if world.Image, err = domain.NewProjectImage(domain.ProjectImageInput{
		Repository: project.Repo, RepositoryID: project.RepositoryID,
		CommitSHA: baseSHA, RecipeDigest: verify.RecipeDigest(project.Recipe),
		PreparationCommand: []string{"/usr/bin/true"},
		BaseImageRef:       scenarioImageRef("base", "1"),
		ImageRef:           scenarioImageRef("project", strconv.Itoa(index+2)),
	}); err != nil {
		return scenarioProjectWorld{}, fmt.Errorf("image: %w", err)
	}
	evidence, err := domain.NewWorkflowAuditEvidence([]byte(
		`{"version":"freeside-workflow-audit/scenario","repo":"` + project.Repo + `","workflows":[]}`))
	if err != nil {
		return scenarioProjectWorld{}, fmt.Errorf("workflow audit: %w", err)
	}
	if world.Profile, err = domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: project.Repo, RepositoryID: project.RepositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanPlanPreferred, MessageRuleset: domain.MessageRulesetGitHub1,
		WorkflowAuditDigest: evidence.Digest(),
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: fake.DefaultReviewConfigurationDigest,
		},
	}); err != nil {
		return scenarioProjectWorld{}, fmt.Errorf("trust profile: %w", err)
	}
	world.Audit = domain.WorkflowAudit{
		Repo: project.Repo, AuditedCommitSHA: baseSHA, AuditedAt: now,
		WorkflowAuditDigest: world.Profile.WorkflowAuditDigest, Evidence: &evidence,
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
	return world, nil
}

func seedScenarioRecords(
	ctx context.Context, st *store.Store, sc Scenario, world scenarioWorld,
	ceiling domain.CapabilitySnapshot, lineupRevision domain.Digest, now time.Time,
) error {
	subscriptions := sc.Subscriptions()
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		return fmt.Errorf("seed scenario adapter conformance: %w", err)
	}
	launchCapabilities := domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
		domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
		domain.LaunchCapRouteStoreContract)
	adapterConformance, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: adapter.Digest, RunnerClass: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
		ProvedCapabilities: launchCapabilities,
		ProvedAt:           now,
	})
	if err != nil {
		return fmt.Errorf("seed scenario adapter conformance: %w", err)
	}
	conformance, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
		ConfigurationDigest: world.Backend.ConfigurationDigest(), Capabilities: ceiling, ProvedAt: now,
	})
	if err != nil {
		return fmt.Errorf("seed scenario conformance: %w", err)
	}
	cordoned, err := scenarioCordonedProofs(world, adapter.Digest, launchCapabilities, now)
	if err != nil {
		return fmt.Errorf("seed scenario cordoned proofs: %w", err)
	}
	err = st.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.LatestTrustProfile(ctx, scenarioRepo); err == nil ||
			errors.Is(err, store.ErrTrustProfileUnreadable) {
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		executions := 4
		if sc.Outbound != nil {
			executions += 2 * len(world.Projects)
		}
		generations := make([]domain.EnrollmentGeneration, len(subscriptions))
		for i, subscription := range subscriptions {
			if generations[i], err = seedScenarioSubscription(ctx, tx, subscription, executions, now); err != nil {
				return err
			}
		}
		if sc.SecondSubscription {
			enrollments := make([]domain.ClientEnrollmentID, len(subscriptions))
			for i, subscription := range subscriptions {
				enrollments[i] = subscription.Enrollment.ID
			}
			if _, err := tx.AppendRoutingPolicy(ctx, domain.RoutingPolicyInput{
				Roles:  []domain.RoutingPolicyRole{{Role: domain.RoleImplementer, Enrollments: enrollments}},
				Source: domain.RoutingPolicySourceCLISet, SetBy: "scenario", LineupRevision: lineupRevision,
			}, now); err != nil {
				return err
			}
		}
		if refusal := sc.QuotaRefusal; refusal != nil && refusal.ResetAfter == 0 {
			for i, subscription := range subscriptions {
				if err := seedScenarioResetlessReading(ctx, tx, subscription, generations[i], refusal.Window, now); err != nil {
					return err
				}
			}
		}
		for _, reviewer := range fake.ReviewIdentities() {
			if err := tx.RecordUsagePool(ctx, domain.UsagePool{
				ID: reviewer.EffectiveUsagePool(), Provider: reviewer.Provider, MaxParallelExecutions: 4, MaxCallsPerSite: 1,
			}, now); err != nil {
				return err
			}
			if err := tx.RecordAuthIdentity(ctx, reviewer, now); err != nil {
				return err
			}
		}
		for _, project := range world.Projects {
			if err := tx.RecordProjectImage(ctx, project.Image); err != nil {
				return err
			}
		}
		if _, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, conformance); err != nil {
			return err
		}
		if _, err := tx.RecordAdapterConformance(ctx, adapterConformance); err != nil {
			return err
		}
		if cordoned != nil {
			if _, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, cordoned.backend); err != nil {
				return err
			}
			if _, err := tx.RecordAdapterConformance(ctx, cordoned.adapter); err != nil {
				return err
			}
		}
		for _, project := range world.Projects {
			if err := tx.RecordTrustProfile(ctx, project.Profile, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("seed scenario records: %w", err)
	}
	return nil
}

type scenarioCordonedProof struct {
	backend domain.BackendConformance
	adapter domain.AdapterConformance
}

func scenarioCordonedProofs(
	world scenarioWorld, adapter domain.Digest, launchCapabilities domain.LaunchCapabilitySet, now time.Time,
) (*scenarioCordonedProof, error) {
	if world.Cordon == nil {
		return nil, nil
	}
	backend, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		ConfigurationDigest: world.Cordon.ConfigurationDigest(), Capabilities: domain.CordonedCapabilities(),
		ProvedAt: now,
	})
	if err != nil {
		return nil, err
	}
	implementation, err := agentbaseline.RoleLaunch(domain.RoleImplementer)
	if err != nil {
		return nil, err
	}
	proof, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: adapter, RunnerClass: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		Launch: &implementation.Stage,
		ProvedCapabilities: domain.LaunchCapabilitiesProvableUnder(
			domain.BackendCordonedHostProcess, launchCapabilities),
		ProvedAt: now,
	})
	if err != nil {
		return nil, err
	}
	return &scenarioCordonedProof{backend: backend, adapter: proof}, nil
}

func seedScenarioSubscription(
	ctx context.Context, tx *store.WriteTx, subscription ScenarioSubscription, executions int, now time.Time,
) (domain.EnrollmentGeneration, error) {
	identity, enrollment := subscription.Identity, subscription.Enrollment
	if err := tx.RecordUsagePool(ctx, domain.UsagePool{
		ID: identity.EffectiveUsagePool(), Provider: identity.Provider,
		MaxParallelExecutions: executions, MaxCallsPerSite: 1,
	}, now); err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	if err := tx.RecordAuthIdentity(ctx, identity, now); err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	if err := tx.RecordClientEnrollment(ctx, enrollment, now); err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	volume := string(identity.ID) + "-generation"
	manifest := scenarioDigest([]byte(string(identity.ID) + " auth store"))
	holder := domain.InvocationID("inv-scenario-adopt-" + string(identity.ID))
	lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity.ID, holder, &domain.LeaseGenerationBinding{
		EnrollmentID: enrollment.ID, AuthStoreVolume: volume, StoreManifestDigest: new(manifest),
	}, now, now.Add(time.Minute))
	if err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	generation, err := tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: enrollment.ID, AuthStoreVolume: volume, StoreManifestDigest: new(manifest),
		LeaseFence: lease.Fence, AccountBinding: identity.AccountBinding, RecordedAt: now,
	}, now)
	if err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	return generation, tx.ReleaseAuthStoreMutationLease(ctx, identity.ID, holder, lease.Fence, now)
}

func seedScenarioResetlessReading(
	ctx context.Context, tx *store.WriteTx, subscription ScenarioSubscription,
	generation domain.EnrollmentGeneration, window string, now time.Time,
) error {
	return tx.RecordPoolUsageObservation(ctx, domain.PoolUsageObservation{
		Pool: subscription.Identity.EffectiveUsagePool(), Collector: subscription.Enrollment.ID,
		LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: now},
		Windows: []domain.WindowReading{{
			Window: window, EnrollmentID: subscription.Enrollment.ID, Generation: generation.Ordinal,
			Status: domain.WindowStatusAllowed, ObservedAt: now,
		}},
	}, now)
}

func seedScenarioRepository(dir string, files map[string]string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		if sha, err := scenarioGit(dir, "rev-parse", "--verify", "refs/heads/"+scenarioBaseRef); err == nil {
			return sha, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := writeTree(dir, files); err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", scenarioBaseRef},
		{"add", "-A"},
		{"commit", "-q", "-m", "Scenario base"},
	} {
		if _, err := scenarioGit(dir, args...); err != nil {
			return "", err
		}
	}
	return scenarioGit(dir, "rev-parse", "HEAD")
}

func scenarioGit(dir string, args ...string) (string, error) {
	out, code, err := fakeforge.Git(dir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	if code != 0 {
		return "", fmt.Errorf("git %s exited %d: %s", strings.Join(args, " "), code, out)
	}
	return out, nil
}

func writeTree(dir string, files map[string]string) error {
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func writeScenarioSubmission(dir string, sc Scenario, project ScenarioProject) error {
	provenance := domain.KeyProvenance{
		Source: domain.ProvenanceOverride,
		Digest: scenarioDigest([]byte("scenario " + sc.Name + " policy")),
	}
	allowlist := "example.com"
	if sc.Outbound != nil {
		allowlist = scenarioResearchOrigin
	}
	var policy []domain.PolicyKey
	for _, key := range [][2]string{
		{"paths", strings.Join(project.allowedPaths(), ",")},
		{"gates.spec_approval", "true"},
		{"specification.max_iterations", "4"},
		{"budgets.stage_active_time", "1h"},
		{"waiting.spec_approval_attention_after", "1h"},
		{"research.allowlist", allowlist},
		{"research.max_response_bytes", "1024"},
	} {
		policy = append(policy, domain.PolicyKey{Key: key[0], Value: key[1], Provenance: provenance})
	}
	publication := engine.ProductionPublication{
		Title:        *project.Specification.Title,
		Body:         "## Why\n\nThe " + sc.Name + " scenario's scripted change.\n",
		CommitAuthor: scenarioCommitAuthor,
	}
	if sc.Judgments != nil {
		publication = engine.ProductionPublication{CommitAuthor: scenarioCommitAuthor, Recipe: scenarioAuthoredPublicationRecipe}
	}
	inputs := map[string]any{
		"policy.json":      policy,
		"publication.json": publication,
		"work-unit.json":   map[string]string{"completion_criterion": string(domain.CompletionBoundPRMerged)},
	}
	files := map[string]string{"task.md": project.Task}
	for name, value := range inputs {
		body, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		files[name] = string(body) + "\n"
	}
	return writeTree(dir, files)
}

func scenarioImageRef(name, fill string) domain.ImageRef {
	return domain.ImageRef("ghcr.io/freeside-ai/scenario-" + name + "@sha256:" + strings.Repeat(fill, 64))
}

func scenarioDigest(body []byte) domain.Digest {
	return domain.Digest(contentaddr.Sum(body))
}
