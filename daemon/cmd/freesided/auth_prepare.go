package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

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
	if _, err := os.Stat(*dbPath); err != nil {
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

	host := deputyHost{adopt: deps.adopt, inspectImage: deps.inspectImage}
	matches, failure := adoptAgentTree(ctx, host, paths, settings)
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
