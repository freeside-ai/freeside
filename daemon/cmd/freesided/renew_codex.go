package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

func runRenewCodexMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runRenewCodexCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided renew-codex:", err)
		os.Exit(1)
	}
}

func runRenewCodexCommand(
	ctx context.Context, args []string, stdout, stderr io.Writer,
) (err error) {
	return runRenewCodexCommandWithRefresher(ctx, args, stdout, stderr, credential.NewCodexAuthHTTPRefresher())
}

func runRenewCodexCommandWithRefresher(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	refresher credential.CodexAuthRefresher,
) (err error) {
	flags := flag.NewFlagSet("freesided renew-codex", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "SQLite database path (required)")
	authIdentityID := flags.String("auth-identity", "", "Codex auth identity id (required)")
	authStoreRoot := flags.String("auth-store-root", "", "separate private root containing live Codex auth stores (required)")
	authStorePath := flags.String("auth-store", "", "live auth.json path under auth-store-root (required; immutable after initial enrollment)")
	approvedRecipes := digestSetFlag{}
	flags.Var(&approvedRecipes, "approved-recipe",
		"approved verification-recipe digest (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	switch {
	case *dbPath == "":
		return errors.New("-db is required")
	case *authIdentityID == "":
		return errors.New("-auth-identity is required")
	case *authStoreRoot == "":
		return errors.New("-auth-store-root is required")
	case *authStorePath == "":
		return errors.New("-auth-store is required")
	}

	lock, err := requireNoDaemon("renew-codex", *dbPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := topicstore.InspectKey(*dbPath); err != nil {
		return fmt.Errorf("inspect store topic key: %w", err)
	}
	st, err := store.OpenExisting(
		ctx, *dbPath, store.Options{ApprovedRecipes: approvedRecipes},
	)
	if err != nil {
		return fmt.Errorf("open existing store without migration (use a schema-compatible daemon or the supported runtime upgrade): %w", err)
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	result, err := credential.RenewCodexAuth(ctx, credential.CodexAuthRenewalConfig{
		AuthStoreRoot: *authStoreRoot, AuthStorePath: *authStorePath,
		AuthIdentityID: domain.AuthIdentityID(*authIdentityID),
		AuthState:      credential.NewCodexAuthStore(st, time.Now), AuthStoreLeaser: credential.NewStoreLeaser(st),
		AuthRefresher:               refresher,
		AccessTokenLifetimeFloor:    credential.CodexAuthProductionLifetimeFloor,
		AccessTokenRefreshThreshold: credential.CodexAuthProductionRefreshThreshold,
	})
	if err != nil {
		if errors.Is(err, domain.ErrUnapprovedRecipe) {
			return fmt.Errorf(
				"the store contains recipe-gated evidence; pass each approved "+
					"verification-recipe digest with -approved-recipe: %w", err)
		}
		return err
	}
	enrollments, err := codexOAuthEnrollments(ctx, st, result.AuthIdentityID)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: enrollments not read, so none is listed for model discovery: %v\n", err)
	} else {
		noteCodexModelDiscovery(stderr, enrollments)
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write renewal result: %w", err)
	}
	return nil
}

func codexOAuthEnrollments(
	ctx context.Context, st *store.Store, identity domain.AuthIdentityID,
) ([]domain.ClientEnrollmentID, error) {
	var ids []domain.ClientEnrollmentID
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		enrollments, err := tx.ListClientEnrollments(ctx, identity)
		for _, enrollment := range enrollments {
			if enrollment.HarnessClient == domain.HarnessClientCodexCLI && enrollment.AuthMethod == domain.AuthMethodOAuth {
				ids = append(ids, enrollment.ID)
			}
		}
		return err
	})
	return ids, err
}
