package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (cfg *authAddConfig) resolveClaudeFlags() error {
	if cfg.AgentImage != "" {
		return errors.New("-agent-image doesn't apply to claude_code, which probes its token with -agent-cli on this host")
	}
	if !filepath.IsAbs(cfg.AgentCLI) {
		return errors.New("-agent-cli must be an absolute path")
	}
	cfg.AgentCLISHA256 = strings.ToLower(cfg.AgentCLISHA256)
	if sum, err := hex.DecodeString(cfg.AgentCLISHA256); err != nil || len(sum) != 32 {
		return errors.New("-agent-cli-sha256 must be 64 hexadecimal digits")
	}
	stateDir, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return fmt.Errorf("resolve -state-dir: %w", err)
	}
	cfg.StateDir = stateDir
	return nil
}

func runAuthAddClaude(
	ctx context.Context, cfg authAddConfig, stdin io.Reader, stdout, stderr io.Writer,
) (err error) {
	cli, err := claudeinference.New(claudeinference.Config{Binary: cfg.AgentCLI, SHA256: cfg.AgentCLISHA256})
	if err != nil {
		return fmt.Errorf("-agent-cli: %w", err)
	}
	if err := requireDatabaseInStateDir(cfg.StateDir, cfg.DBPath); err != nil {
		return err
	}
	token, err := readSetupToken(stdin, stderr)
	if err != nil {
		return err
	}
	lock, err := requireNoDaemon("auth add", cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	st, _, err := openStoreWithTopicKey(ctx, cfg.DBPath, store.Options{ApprovedRecipes: cfg.ApprovedRecipes})
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	hostTokens, err := claudetoken.Open(daemoncompose.ClaudeTokenStoreDir(cfg.StateDir))
	if err != nil {
		return fmt.Errorf("open host token store: %w", err)
	}
	enrollmentID := cfg.enrollmentID()
	result, err := credential.EnrollClaudeSetupToken(ctx, credential.ClaudeEnrollmentConfig{
		Token: token, AuthIdentityID: domain.AuthIdentityID(cfg.AuthIdentityID), EnrollmentID: enrollmentID,
		Route: cfg.Route, CostOwner: cfg.CostOwner, AccountBinding: cfg.Account, EntryName: cfg.AuthVolume,
		Store: credential.NewEnrollmentStore(st), HostTokens: hostTokens, CLI: cli,
		Now: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return explainEnrollmentFailure(err)
	}
	discoverAfterEnrollment(ctx, st, func(
		ctx context.Context, token runnerio.SetupToken,
	) (runnerio.ModelReport, error) {
		return credential.DiscoverClaudeModels(ctx, cli, token)
	}, token, enrollmentID, stderr)
	return writeEnrollmentResult(stdout, result)
}

func requireDatabaseInStateDir(stateDir, dbPath string) error {
	stateInfo, err := os.Stat(stateDir)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	if !stateInfo.IsDir() {
		return fmt.Errorf("state directory %q is not a directory", stateDir)
	}
	dbDir := filepath.Dir(dbPath)
	dbDirInfo, err := os.Stat(dbDir)
	if err != nil {
		return fmt.Errorf("database directory: %w", err)
	}
	if !os.SameFile(stateInfo, dbDirInfo) {
		return fmt.Errorf(
			"-state-dir %s is not the directory that holds the -db database, %s; the daemon reads the token "+
				"from its own state directory, and another root's would lose the token it has", stateDir, dbDir)
	}
	return nil
}

func discoverAfterEnrollment(
	ctx context.Context, st *store.Store, discover daemoncompose.ClaudeModelDiscoverer, token runnerio.SetupToken,
	enrollment domain.ClientEnrollmentID, stderr io.Writer,
) {
	if _, err := daemoncompose.RecordClaudeModelCatalog(ctx, st, discover, token, enrollment,
		func() time.Time { return time.Now().UTC() }); err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: model discovery for %s failed; the next daemon start retries it: %v\n",
			enrollment, err)
	}
}
