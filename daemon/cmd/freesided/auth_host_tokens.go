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
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type hostTokenState string

const (
	hostTokenMatching    hostTokenState = "matching"
	hostTokenAbsent      hostTokenState = "absent"
	hostTokenNotMatching hostTokenState = "not_matching"
	hostTokenDamaged     hostTokenState = "damaged"
	hostTokenUnreadable  hostTokenState = "unreadable"
)

var allHostTokenStates = []hostTokenState{
	hostTokenMatching,
	hostTokenAbsent,
	hostTokenNotMatching,
	hostTokenDamaged,
	hostTokenUnreadable,
}

func (s hostTokenState) valid() bool {
	switch s {
	case hostTokenMatching, hostTokenAbsent, hostTokenNotMatching, hostTokenDamaged, hostTokenUnreadable:
		return true
	default:
		return false
	}
}

type hostTokenMatchedBy string

const (
	hostTokenMatchedTokenDigest  hostTokenMatchedBy = "token_digest"
	hostTokenMatchedVolumeDigest hostTokenMatchedBy = "volume_digest"
)

var allHostTokenMatchedBy = []hostTokenMatchedBy{
	hostTokenMatchedTokenDigest,
	hostTokenMatchedVolumeDigest,
}

func (m hostTokenMatchedBy) valid() bool {
	switch m {
	case hostTokenMatchedTokenDigest, hostTokenMatchedVolumeDigest:
		return true
	default:
		return false
	}
}

type authHostTokensOutput struct {
	Tokens []authHostTokenRow `json:"tokens"`
}

type authHostTokenRow struct {
	EnrollmentID domain.ClientEnrollmentID `json:"enrollment_id"`
	Generation   int                       `json:"generation"`
	Name         string                    `json:"name"`
	State        hostTokenState            `json:"state"`
	MatchedBy    hostTokenMatchedBy        `json:"matched_by,omitempty"`
}

func runAuthHostTokensCommand(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("freesided auth host-tokens", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "existing SQLite database path (required)")
	stateDir := flags.String("state-dir", "", "daemon state directory holding claude-tokens/ (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if *dbPath == "" {
		return errors.New("-db is required")
	}
	if *stateDir == "" {
		return errors.New("-state-dir is required")
	}
	absStateDir, err := filepath.Abs(*stateDir)
	if err != nil {
		return fmt.Errorf("resolve -state-dir: %w", err)
	}
	handle, client, err := openCommandStore(ctx, *dbPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, "/auth/host-tokens", []string{"-db", *dbPath, "-state-dir", absStateDir}, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()

	info, err := os.Stat(absStateDir)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("state directory %q is not a directory", absStateDir)
	}
	hostTokens, err := claudetoken.OpenReadOnly(daemoncompose.ClaudeTokenStoreDir(absStateDir))
	if err != nil {
		return fmt.Errorf("open host token store: %w", err)
	}
	var output authHostTokensOutput
	if err := handle.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		output, err = readAuthHostTokens(ctx, tx, hostTokens)
		return err
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(output); err != nil {
		return fmt.Errorf("write host tokens status: %w", err)
	}
	unmatched := 0
	for _, row := range output.Tokens {
		if row.State != hostTokenMatching {
			unmatched++
		}
	}
	if unmatched > 0 {
		return fmt.Errorf("%d of %d Claude setup-token host entries do not match", unmatched, len(output.Tokens))
	}
	return nil
}

func readAuthHostTokens(
	ctx context.Context, tx *store.ReadTx, hostTokens *claudetoken.Store,
) (authHostTokensOutput, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return authHostTokensOutput{}, err
	}
	output := authHostTokensOutput{Tokens: make([]authHostTokenRow, 0)}
	for _, identity := range identities {
		if !identity.Enabled {
			continue
		}
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return authHostTokensOutput{}, err
		}
		for _, enrollment := range enrollments {
			if enrollment.HarnessClient != domain.HarnessClientClaudeCode ||
				enrollment.AuthMethod != domain.AuthMethodSetupToken {
				continue
			}
			generation, err := tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return authHostTokensOutput{}, err
			}
			state, matchedBy := inspectHostToken(hostTokens, generation)
			output.Tokens = append(output.Tokens, authHostTokenRow{
				EnrollmentID: enrollment.ID,
				Generation:   generation.Ordinal,
				Name:         generation.AuthStoreVolume,
				State:        state,
				MatchedBy:    matchedBy,
			})
		}
	}
	return output, nil
}

func inspectHostToken(
	hostTokens *claudetoken.Store, generation domain.EnrollmentGeneration,
) (hostTokenState, hostTokenMatchedBy) {
	entry, err := hostTokens.Read(generation.AuthStoreVolume)
	if err != nil {
		switch {
		case errors.Is(err, claudetoken.ErrAbsent):
			return hostTokenAbsent, ""
		case errors.Is(err, claudetoken.ErrDamaged):
			return hostTokenDamaged, ""
		default:
			return hostTokenUnreadable, ""
		}
	}
	recorded := generation.StoreManifestDigest
	if recorded == nil {
		return hostTokenNotMatching, ""
	}
	var matchedBy hostTokenMatchedBy
	switch {
	case entry.TokenDigest == *recorded:
		matchedBy = hostTokenMatchedTokenDigest
	case slices.Contains(entry.VolumeDigests, *recorded):
		matchedBy = hostTokenMatchedVolumeDigest
	default:
		return hostTokenNotMatching, ""
	}
	if _, err := runnerio.NewSetupToken(entry.Token); err != nil {
		return hostTokenDamaged, ""
	}
	return hostTokenMatching, matchedBy
}
