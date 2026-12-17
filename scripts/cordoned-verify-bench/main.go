package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type outputPayload struct {
	FullProofMS float64                                  `json:"full_proof_ms"`
	CheckPhases map[string]daemoncompose.BenchCheckPhase `json:"check_phases"`
	Report      engine.BenchVerificationReport           `json:"report"`
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "cordon" {
		os.Exit(cordonhost.Main(os.Args[2:], ""))
	}
	fs := flag.NewFlagSet("verifybench4817", flag.ExitOnError)
	stateDir := fs.String("state-dir", "", "")
	checkoutDir := fs.String("checkout-dir", "", "")
	projectsDir := fs.String("projects-dir", "", "")
	claudeCLI := fs.String("claude-cli", "", "")
	claudeSHA := fs.String("claude-sha256", "", "")
	repo := fs.String("repo", "freeside-ai/freeside", "")
	baseRef := fs.String("base-ref", "main", "")
	baseSHA := fs.String("base-sha", "", "")
	headSHA := fs.String("head-sha", "", "")
	changesJSON := fs.String("changes-json", "", "")
	maxPlaces := fs.Int("max-places", 0, "")
	cacheMode := fs.String("cache-mode", daemoncompose.BenchCacheWarm, "")
	outJSON := fs.String("out-json", "", "")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}

	if err := run(
		*stateDir, *checkoutDir, *projectsDir, *claudeCLI, *claudeSHA,
		*repo, *baseRef, *baseSHA, *headSHA, *changesJSON,
		*maxPlaces, *cacheMode, *outJSON,
	); err != nil {
		fmt.Fprintf(os.Stderr, "verifybench4817: %v\n", err)
		os.Exit(1)
	}
}

func run(
	stateDir, checkoutDir, projectsDir, claudeCLI, claudeSHA, repo, baseRef, baseSHA, headSHA, changesJSON string,
	maxPlaces int, cacheMode, outJSON string,
) error {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	recipeBytes, err := verify.ReadRecipeAtCommit(ctx, "git", checkoutDir, baseSHA)
	if err != nil {
		return fmt.Errorf("read base recipe: %w", err)
	}
	recipeDigest := verify.RecipeDigest(recipeBytes)

	dbPath := filepath.Join(stateDir, "freeside.db")
	st, err := store.Open(ctx, dbPath, store.Options{
		ApprovedRecipes: map[domain.Digest]bool{recipeDigest: true},
	})
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = st.Close() }()

	blobs, err := signet.NewBlobStore(filepath.Join(stateDir, "blobs"))
	if err != nil {
		return fmt.Errorf("blob store: %w", err)
	}
	account, err := cordon.LookupAccount()
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	cfg, err := cordon.NewConfig(cordon.BackendConfig{
		AgentCLI:        claudeCLI,
		AgentCLISHA256:  claudeSHA,
		Projects:        projectsDir,
		StallLimit:      cordon.DefaultStallLimit,
		EndGrace:        cordon.DefaultEndGrace,
		EndProofTimeout: cordon.DefaultEndProofTimeout,
		Database:        dbPath,
	}, account, stateDir, nil, nil)
	if err != nil {
		return fmt.Errorf("cordon config: %w", err)
	}

	composed, err := daemoncompose.ComposeBenchCordon(ctx, st, cfg, cacheMode, logger)
	if err != nil {
		return fmt.Errorf("compose bench cordon: %w", err)
	}

	rawChanges, err := os.ReadFile(changesJSON)
	if err != nil {
		return fmt.Errorf("read changes json: %w", err)
	}
	var changes []importer.Change
	if err := json.Unmarshal(rawChanges, &changes); err != nil {
		return fmt.Errorf("parse changes json: %w", err)
	}

	report, err := engine.RunBenchVerification(ctx, engine.BenchVerificationRequest{
		Store:       st,
		Blobs:       blobs,
		Cordon:      composed.Backend,
		CheckPort:   composed.Port,
		RunsRoot:    composed.RunsRoot,
		WorkDir:     filepath.Join(stateDir, "work"),
		ScratchDir:  filepath.Join(stateDir, "verify-scratch"),
		CheckoutDir: checkoutDir,
		Repo:        repo,
		BaseRef:     baseRef,
		BaseSHA:     baseSHA,
		HeadSHA:     headSHA,
		Changes:     changes,
		MaxPlaces:   maxPlaces,
		Logger:      logger,
	})
	if err != nil {
		return err
	}

	payload, err := json.MarshalIndent(outputPayload{
		FullProofMS: composed.FullProofMS,
		CheckPhases: composed.Phases(),
		Report:      report,
	}, "", "  ")
	if err != nil {
		return err
	}
	if outJSON != "" {
		return os.WriteFile(outJSON, append(payload, '\n'), 0o600)
	}
	_, err = os.Stdout.Write(append(payload, '\n'))
	return err
}
