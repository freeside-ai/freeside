package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type deputyPaths struct {
	StateRoot   string
	Settings    string
	DB          string
	Acquisition string
	Patch       string
	AdoptReport string
	AdoptLog    string
	TreeScratch string
}

func newDeputyPaths(stateRoot string) deputyPaths {
	return deputyPaths{
		StateRoot:   stateRoot,
		Settings:    filepath.Join(stateRoot, "settings.json"),
		DB:          filepath.Join(stateRoot, "freeside.db"),
		Acquisition: filepath.Join(stateRoot, "rig-acquisition.json"),
		Patch:       filepath.Join(stateRoot, "agent-tree.patch"),
		AdoptReport: filepath.Join(stateRoot, "auth-adopt.json"),
		AdoptLog:    filepath.Join(stateRoot, "auth-adopt.log"),
		TreeScratch: filepath.Join(stateRoot, "agent-tree-scratch"),
	}
}

type deputySelfCheckResult struct {
	Failed      []string
	Remediation string
}

func (r deputySelfCheckResult) passed() bool { return len(r.Failed) == 0 }

type authPrepareDeps struct {
	adopt        authAdoptDeps
	inspectImage func(ctx context.Context, ref string) error
}

func productionAuthPrepareDeps() authPrepareDeps {
	return authPrepareDeps{adopt: productionAuthAdoptDeps(), inspectImage: func(ctx context.Context, ref string) error {
		return daemoncompose.CheckImageInStore(ctx, deputyContainerBin, ref)
	}}
}

type authPrepareResult struct {
	RecordedIdentities        []domain.AuthIdentityID `json:"recorded_identities"`
	AgentTreeMatches          bool                    `json:"agent_tree_matches"`
	Patch                     string                  `json:"patch"`
	AdoptReport               string                  `json:"adopt_report"`
	AdoptLog                  string                  `json:"adopt_log"`
	ReviewConfigurationDigest domain.Digest           `json:"review_configuration_digest,omitempty"`
}

func runAuthPrepareCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer, deps authPrepareDeps,
) error {
	flags := flag.NewFlagSet("freesided auth prepare", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path of a stopped daemon (required)")
	create := flags.Bool("create", false, "create -db if absent, when its parent directory already exists")
	settingsPath := flags.String("settings", "", "absolute path of the deputy settings.json to prepare (required)")
	outDir := flags.String("out", "", "absolute directory for the tree patch and the adoption report and log (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	switch {
	case flags.NArg() != 0:
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	case *dbPath == "":
		return errors.New("-db is required")
	case !filepath.IsAbs(*settingsPath):
		return errors.New("-settings must be an absolute path")
	case !filepath.IsAbs(*outDir):
		return errors.New("-out must be an absolute path")
	}
	if *create {
		parent := filepath.Dir(*dbPath)
		info, err := os.Stat(parent)
		if err != nil {
			return fmt.Errorf("-db parent directory %s: %w", parent, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("-db parent directory %s is not a directory", parent)
		}
	} else if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("-db: %w", err)
	}
	settings, err := loadDeputySettings(*settingsPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*outDir, 0o700); err != nil {
		return err
	}
	scratchRoot, err := os.MkdirTemp(*outDir, "agent-tree-scratch-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratchRoot) }()
	paths := deputyPaths{
		DB:          *dbPath,
		Patch:       filepath.Join(*outDir, "agent-tree.patch"),
		AdoptReport: filepath.Join(*outDir, "auth-adopt.json"),
		AdoptLog:    filepath.Join(*outDir, "auth-adopt.log"),
		TreeScratch: filepath.Join(scratchRoot, "repository"),
	}
	if err := withStoppedDaemonStore(ctx, paths.DB, settings, func(st *store.Store) error {
		return recordDeputyIdentities(ctx, st, settings, deps.adopt.now)
	}); err != nil {
		return err
	}
	identities, err := deputyIdentities(settings)
	if err != nil {
		return err
	}
	result := authPrepareResult{
		RecordedIdentities: make([]domain.AuthIdentityID, 0, len(identities)),
		Patch:              paths.Patch, AdoptReport: paths.AdoptReport, AdoptLog: paths.AdoptLog,
	}
	for _, identity := range identities {
		result.RecordedIdentities = append(result.RecordedIdentities, identity.ID)
	}

	matches, failure := adoptAgentTree(ctx, deps, paths, settings)
	if !failure.passed() {
		return fmt.Errorf("%s failed: %s", strings.Join(failure.Failed, ", "), failure.Remediation)
	}
	result.AgentTreeMatches = matches
	if matches {
		if err := withStoppedDaemonStore(ctx, paths.DB, settings, func(st *store.Store) error {
			cfg := daemoncompose.NewClaudeDriverConfig(settings.runSettings(deputyContainerBin),
				prodRunLaunch("", settings.Prod.AppStateDir, settings.Prod.AppCredentialsDir, settings.Listen))
			var err error
			result.ReviewConfigurationDigest, err = prodReviewConfigurationDigest(ctx, st, cfg, deps.adopt.now())
			return err
		}); err != nil {
			return err
		}
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write auth prepare result: %w", err)
	}
	return nil
}

func withStoppedDaemonStore(
	ctx context.Context, dbPath string, settings loadedDeputySettings, fn func(*store.Store) error,
) error {
	lock, err := requireNoDaemon("auth prepare", dbPath)
	if err != nil {
		return err
	}
	return errors.Join(withDeputyStore(ctx, dbPath, settings, fn), lock.Close())
}

func prodReviewConfigurationDigest(
	ctx context.Context, st *store.Store, cfg daemoncompose.ClaudeDriverConfig, now time.Time,
) (domain.Digest, error) {
	agents, err := daemoncompose.LoadAgentSelection(ctx, cfg)
	if err != nil {
		return "", err
	}
	if cfg, err = daemoncompose.ResolveReviewSelection(ctx, st, agents.Tree, cfg, now); err != nil {
		return "", err
	}
	return daemoncompose.ClaudeReviewConfigurationDigest(cfg)
}

func withDeputyStore(
	ctx context.Context, dbPath string, settings loadedDeputySettings, fn func(*store.Store) error,
) (err error) {
	st, _, err := openStoreWithTopicKey(ctx, dbPath, store.Options{
		ApprovedRecipes: settings.storeRecipes(),
		ServedBranches: []store.ServedBranch{{
			RepositoryID: settings.Repository.RepositoryID,
			Branch:       settings.Repository.BaseRef,
		}},
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	return fn(st)
}

func recordDeputyIdentities(
	ctx context.Context, st *store.Store, settings loadedDeputySettings, now func() time.Time,
) error {
	identities, err := deputyIdentities(settings)
	if err != nil {
		return err
	}
	named := map[domain.AuthIdentityID]bool{domain.AuthIdentityID(settings.AgentTree.ReviewAuthIdentity): true}
	for _, identity := range identities {
		named[identity.ID] = true
	}
	return st.Write(ctx, func(tx *store.WriteTx) error {
		recorded, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range recorded {
			if identity.Enabled && identity.Provider == domain.AuthProviderClaude && identity.Interim.AuthStoreVolume != "" &&
				!named[identity.ID] {
				return fmt.Errorf("recorded Claude auth identity %s is neither writer nor the reviewer in the settings: "+
					"name it in agent_tree, or start on a fresh root", identity.ID)
			}
		}
		for _, identity := range identities {
			stored, err := tx.GetAuthIdentity(ctx, identity.ID)
			switch {
			case err == nil:
				if !stored.SameFixedBindings(identity) {
					return fmt.Errorf("recorded auth identity %s differs from the settings", identity.ID)
				}
				continue
			case !errors.Is(err, store.ErrNotFound):
				return err
			}
			if err := tx.RecordAuthIdentity(ctx, identity, now()); err != nil {
				return err
			}
		}
		return nil
	})
}

func deputyIdentities(settings loadedDeputySettings) ([]domain.AuthIdentity, error) {
	writer := func(id, volume string) domain.AuthIdentity {
		return domain.AuthIdentity{
			ID: domain.AuthIdentityID(id), Provider: domain.AuthProviderClaude,
			AuthStoreMutationLease: true, Enabled: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: volume, RefreshStrategy: domain.RefreshOnDemand},
		}
	}
	identities := []domain.AuthIdentity{writer(settings.AgentTree.AuthIdentity, settings.AgentTree.AuthVolume)}
	if second := settings.AgentTree.SecondWriter; second != nil {
		identities = append(identities, writer(second.AuthIdentity, second.AuthVolume))
	}
	if settings.reviewHarness() == domain.HarnessClientCodexCLI {
		reviewSnapshot, err := filepath.EvalSymlinks(settings.Review.AuthSnapshot)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("review.auth_snapshot %s does not exist: enroll the reviewer before "+
				"the first start with freesided enroll-codex -db <root>/daemon/freeside.db -project %s "+
				"-auth-identity %s -input-root <separate login root> -input-file <login auth.json> "+
				"-auth-store-root %s -auth-store %s (docs/production-walkthrough.md, Enroll The Reviewer "+
				"Before The First Start); never put a raw codex login at that path",
				settings.Review.AuthSnapshot, settings.Repository.Project,
				settings.AgentTree.ReviewAuthIdentity, settings.Review.InputRoot, settings.Review.AuthSnapshot)
		}
		if err != nil {
			return nil, fmt.Errorf("review.auth_snapshot: %w", err)
		}
		identities = append(identities, domain.AuthIdentity{
			ID: domain.AuthIdentityID(settings.AgentTree.ReviewAuthIdentity), Provider: domain.AuthProviderOpenAI,
			AuthStoreMutationLease: true, Enabled: true,
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: reviewSnapshot, RefreshStrategy: domain.RefreshOnDemand,
				SupportsReadOnlyAuthSnapshot: true,
			},
		})
	}
	return identities, nil
}

func adoptAgentTree(
	ctx context.Context, host authPrepareDeps, paths deputyPaths, settings loadedDeputySettings,
) (bool, deputySelfCheckResult) {
	failed := func(remediation string) (bool, deputySelfCheckResult) {
		return false, deputySelfCheckResult{Failed: []string{"agent_tree"}, Remediation: remediation}
	}
	if err := removeIfPresent(paths.Patch); err != nil {
		return failed("could not clear " + paths.Patch)
	}
	if err := host.inspectImage(ctx, settings.Images.Exporter); err != nil {
		evidence, fix := daemoncompose.ImageStoreFailure(settings.Images.Exporter, err)
		return false, deputySelfCheckResult{
			Failed: []string{"exporter_image"}, Remediation: "images.exporter " + evidence + "; " + fix,
		}
	}
	report, err := os.OpenFile(paths.AdoptReport, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return failed("could not write " + paths.AdoptReport)
	}
	defer func() { _ = report.Close() }()
	log, err := os.OpenFile(paths.AdoptLog, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return failed("could not write " + paths.AdoptLog)
	}
	defer func() { _ = log.Close() }()
	adoptErr := runAuthAdoptCommand(ctx, deputyAdoptArgs(settings, paths), report, log, host.adopt)
	if adoptErr != nil {
		_, _ = fmt.Fprintln(log, "freesided auth adopt:", adoptErr)
	}
	if info, err := os.Stat(paths.Patch); adoptErr != nil || err != nil || info.Size() == 0 {
		return failed(fmt.Sprintf("auth adopt failed or emitted no tree patch; its report is %s and its log is %s",
			paths.AdoptReport, paths.AdoptLog))
	}
	matches, err := agentTreeMatches(ctx, paths.Patch, settings.AgentTree.Checkout, settings.AgentTree.Commit,
		paths.TreeScratch)
	if err != nil {
		_, _ = fmt.Fprintln(log, "compare agent tree:", err)
		return failed(fmt.Sprintf("could not compare %s with the agent tree checkout %s; see %s",
			paths.Patch, settings.AgentTree.Checkout, paths.AdoptLog))
	}
	return matches, deputySelfCheckResult{}
}

func deputyAdoptArgs(settings loadedDeputySettings, paths deputyPaths) []string {
	args := []string{
		"-db", paths.DB,
		"-approved-recipe", string(settings.ApprovedRecipe),
		"-auth-identity", settings.AgentTree.AuthIdentity,
		"-review-auth-identity", settings.AgentTree.ReviewAuthIdentity,
		"-cost-owner", settings.AgentTree.CostOwner,
		"-review-cost-owner", settings.AgentTree.ReviewCostOwner,
		"-claude-account", settings.AgentTree.ClaudeAccount,
		"-exporter-image", settings.Images.Exporter,
		"-review-harness", string(settings.reviewHarness()),
		"-review-model", settings.Review.Model,
		"-review-effort", string(settings.Review.Effort),
		"-terms-basis-date", settings.AgentTree.TermsBasisDate,
		"-pricing-revision", settings.AgentTree.PricingRevision,
		"-offer-not-after", settings.AgentTree.OfferNotAfter,
		"-prompt-package", settings.Prompts.PromptPackage,
		"-specification-prompt-package", settings.Prompts.SpecificationPromptPackage,
		"-remediation-prompt-package", settings.Prompts.RemediationPromptPackage,
	}
	for _, recipe := range settings.RetainedRecipes {
		args = append(args, "-approved-recipe", string(recipe))
	}
	if settings.reviewHarness() == domain.HarnessClientCodexCLI {
		args = append(args, "-auth-store-root", settings.Review.InputRoot)
	}
	for _, writer := range settings.writerSelections() {
		args = append(args,
			"-"+string(writer.role)+"-model", writer.selection.Model,
			"-"+string(writer.role)+"-effort", string(writer.selection.Effort))
	}
	if escalated := settings.Writers.SpecifierEscalated; escalated != nil {
		args = append(args,
			"-specifier-escalated-model", escalated.Model,
			"-specifier-escalated-effort", string(escalated.Effort))
	}
	if second := settings.AgentTree.SecondWriter; second != nil {
		args = append(args,
			"-second-auth-identity", second.AuthIdentity,
			"-second-cost-owner", second.CostOwner,
			"-second-claude-account", second.ClaudeAccount)
	}
	if settings.Judgment.Model != "" {
		args = append(args,
			"-judgment-model", settings.Judgment.Model,
			"-judgment-effort", string(settings.Judgment.Effort),
			"-judgment-publication-author-prompt", settings.Judgment.PublicationAuthorPrompt)
	}
	return append(args, "-patch", paths.Patch)
}
