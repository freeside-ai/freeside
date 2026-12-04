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
	DBPath         string
	AuthIdentityID string
}

// authWithdrawApprovalResult reports whether an approval was live to end.
type authWithdrawApprovalResult struct {
	EnrollmentID domain.ClientEnrollmentID `json:"enrollment_id"`
	Withdrawn    bool                      `json:"withdrawn"`
}

// runAuthWithdrawApprovalCommand ends the standing approval on an
// Antigravity enrollment (#3946), so every later Antigravity call no person
// starts refuses until the owner signs in again with a new one. It refuses
// a running daemon, as auth re-enroll does, so the withdrawal lands with no
// call in flight that read the approval before it. Ending when none is live
// is not an error; the result says which.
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
	// The id auth add derives, so the commands name one enrollment.
	result := authWithdrawApprovalResult{
		EnrollmentID: domain.ClientEnrollmentID(cfg.AuthIdentityID + "/" + string(domain.HarnessClientAntigravityCLI)),
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		result.Withdrawn, err = tx.EndAntigravityCallApproval(ctx, result.EnrollmentID, time.Now().UTC())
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
	var client string
	flags := flag.NewFlagSet("freesided auth withdraw-approval", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.DBPath, "db", "", "SQLite database path (required)")
	flags.StringVar(&client, "client", "", "harness client: antigravity_cli (required)")
	flags.StringVar(&cfg.AuthIdentityID, "auth-identity", "", "enrolled auth identity id (required)")
	if err := flags.Parse(args); err != nil {
		return authWithdrawApprovalConfig{}, err
	}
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
