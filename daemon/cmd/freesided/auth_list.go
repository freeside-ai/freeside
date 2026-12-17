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

type authListOutput struct {
	Identities []authListIdentity `json:"identities"`
}

type authListIdentity struct {
	ID                    domain.AuthIdentityID `json:"id"`
	Provider              string                `json:"provider"`
	Label                 string                `json:"label"`
	Enabled               bool                  `json:"enabled"`
	CostOwner             string                `json:"cost_owner"`
	UsagePool             domain.UsagePoolID    `json:"usage_pool"`
	MaxParallelExecutions int                   `json:"max_parallel_executions"`
	MaxCallsPerSite       int                   `json:"max_calls_per_site"`
	Interim               bool                  `json:"interim"`
	Enrollments           []authListEnrollment  `json:"enrollments"`
}

type authListEnrollment struct {
	ID              domain.ClientEnrollmentID `json:"id"`
	HarnessClient   domain.HarnessClientKind  `json:"harness_client"`
	Route           string                    `json:"route"`
	AuthMethod      domain.AuthMethod         `json:"auth_method"`
	CredentialMode  domain.CredentialMode     `json:"credential_mode"`
	RefreshStrategy domain.RefreshStrategy    `json:"refresh_strategy"`
	Generation      *int                      `json:"generation"`
	TokenExpiry     *time.Time                `json:"token_expiry"`
	RecordedAt      *time.Time                `json:"recorded_at"`
	SignIns         []authListSignIn          `json:"sign_ins,omitempty"`
	ModelCatalog    *authListModelCatalog     `json:"model_catalog"`
}

type authListSignIn struct {
	ExecutionHostID domain.ExecutionHostID `json:"execution_host_id"`
	Generation      int                    `json:"generation"`
	RecordedAt      time.Time              `json:"recorded_at"`
	LapsedAt        *time.Time             `json:"lapsed_at"`
}

type authListModelCatalog struct {
	HarnessBuild string                   `json:"harness_build"`
	ObservedAt   time.Time                `json:"observed_at"`
	Models       []domain.DiscoveredModel `json:"models"`
}

func runAuthListCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("freesided auth list", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if *dbPath == "" {
		return errors.New("-db is required")
	}
	handle, client, err := openCommandStore(ctx, *dbPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, "/auth/list", args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	var output authListOutput
	if err := handle.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		output, err = readAuthList(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(output); err != nil {
		return fmt.Errorf("write auth list: %w", err)
	}
	return nil
}

func readAuthList(ctx context.Context, tx *store.ReadTx) (authListOutput, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return authListOutput{}, err
	}
	output := authListOutput{Identities: make([]authListIdentity, 0, len(identities))}
	for _, identity := range identities {
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return authListOutput{}, err
		}
		pool, err := tx.GetUsagePool(ctx, identity.EffectiveUsagePool())
		if err != nil {
			return authListOutput{}, err
		}
		listed := authListIdentity{
			ID: identity.ID, Provider: string(identity.Provider),
			Label:   maskAccountBinding(identity.AccountBinding),
			Enabled: identity.Enabled, CostOwner: identity.CostOwner, UsagePool: pool.ID,
			MaxParallelExecutions: pool.MaxParallelExecutions,
			MaxCallsPerSite:       pool.MaxCallsPerSite,
			Interim:               identity.Interim.Present(),
			Enrollments:           make([]authListEnrollment, 0, len(enrollments)),
		}
		for _, enrollment := range enrollments {
			entry := authListEnrollment{
				ID: enrollment.ID, HarnessClient: enrollment.HarnessClient, Route: enrollment.Route,
				AuthMethod: enrollment.AuthMethod, CredentialMode: enrollment.CredentialMode,
				RefreshStrategy: enrollment.RefreshStrategy,
			}
			if err := listGenerations(ctx, tx, enrollment, &entry); err != nil {
				return authListOutput{}, err
			}
			catalog, err := tx.GetDiscoveredModelCatalog(ctx, enrollment.ID)
			switch {
			case err == nil:
				entry.ModelCatalog = &authListModelCatalog{
					HarnessBuild: catalog.HarnessBuild, ObservedAt: catalog.ObservedAt, Models: catalog.Models,
				}
			case !errors.Is(err, store.ErrNotFound):
				return authListOutput{}, err
			}
			listed.Enrollments = append(listed.Enrollments, entry)
		}
		output.Identities = append(output.Identities, listed)
	}
	return output, nil
}

func maskAccountBinding(binding string) string {
	const mask = "****"
	runes := []rune(binding)
	switch {
	case len(runes) == 0:
		return ""
	case len(runes) <= 8:
		return mask
	}
	return mask + string(runes[len(runes)-4:])
}

func listGenerations(
	ctx context.Context, tx *store.ReadTx, enrollment domain.ClientEnrollment, entry *authListEnrollment,
) error {
	generations, err := tx.CurrentEnrollmentGenerations(ctx, enrollment.ID)
	if err != nil {
		return err
	}
	for _, generation := range generations {
		if !enrollment.AuthMethod.SignsInPerHost() {
			entry.Generation = &generation.Ordinal
			entry.TokenExpiry = generation.TokenExpiry
			entry.RecordedAt = &generation.RecordedAt
			continue
		}
		signIn := authListSignIn{
			ExecutionHostID: generation.ExecutionHostID, Generation: generation.Ordinal, RecordedAt: generation.RecordedAt,
		}
		lapse, err := tx.GetSignInLapse(ctx, enrollment.ID, generation.Ordinal)
		switch {
		case err == nil:
			signIn.LapsedAt = &lapse.ObservedAt
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		entry.SignIns = append(entry.SignIns, signIn)
	}
	return nil
}
