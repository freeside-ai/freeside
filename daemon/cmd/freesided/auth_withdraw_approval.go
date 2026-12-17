package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type authWithdrawApprovalConfig struct {
	DBPath          string
	AuthIdentityID  string
	ExecutionHostID domain.ExecutionHostID
}

type authWithdrawApprovalResult struct {
	EnrollmentID    domain.ClientEnrollmentID `json:"enrollment_id"`
	ExecutionHostID domain.ExecutionHostID    `json:"execution_host_id,omitempty"`
	Withdrawn       bool                      `json:"withdrawn"`
}

func runAuthWithdrawApprovalCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	cfg, err := parseAuthWithdrawApprovalConfig(args, stderr)
	if err != nil {
		return err
	}
	lock, err := requireNoDaemon("auth withdraw-approval", cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	st, _, err := openStoreWithTopicKey(ctx, cfg.DBPath, store.Options{})
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	result := authWithdrawApprovalResult{
		EnrollmentID:    domain.ClientEnrollmentID(cfg.AuthIdentityID + "/" + string(domain.HarnessClientAntigravityCLI)),
		ExecutionHostID: cfg.ExecutionHostID,
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		now := time.Now().UTC()
		var err error
		if cfg.ExecutionHostID == "" {
			result.Withdrawn, err = tx.EndAntigravityCallApprovals(ctx, result.EnrollmentID, now)
			return err
		}
		if _, err := tx.ExecutionHost(ctx, cfg.ExecutionHostID); err != nil {
			return err
		}
		result.Withdrawn, err = tx.EndHostAntigravityCallApproval(ctx, result.EnrollmentID, cfg.ExecutionHostID, now)
		return err
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write withdrawal result: %w", err)
	}
	return nil
}

func parseAuthWithdrawApprovalConfig(args []string, stderr io.Writer) (authWithdrawApprovalConfig, error) {
	var cfg authWithdrawApprovalConfig
	var client, host string
	flags := flag.NewFlagSet("freesided auth withdraw-approval", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.StringVar(&client, "client", "", "harness client: antigravity_cli (required)")
	flags.StringVar(&cfg.AuthIdentityID, "auth-identity", "", "enrolled auth identity id (required)")
	flags.StringVar(&host, "host", "", "execution host id whose approval ends; every host's when omitted")
	if err := flags.Parse(args); err != nil {
		return authWithdrawApprovalConfig{}, err
	}
	cfg.ExecutionHostID = domain.ExecutionHostID(host)
	if flags.NArg() != 0 {
		return authWithdrawApprovalConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	for _, flag := range []struct{ name, value string }{
		{"db", cfg.DBPath}, {"client", client}, {"auth-identity", cfg.AuthIdentityID},
	} {
		if flag.value == "" {
			return authWithdrawApprovalConfig{}, fmt.Errorf("-%s is required", flag.name)
		}
	}
	if domain.HarnessClientKind(client) != domain.HarnessClientAntigravityCLI {
		return authWithdrawApprovalConfig{}, fmt.Errorf(
			"-client %s: a standing call approval exists only for antigravity_cli", client)
	}
	return cfg, nil
}
