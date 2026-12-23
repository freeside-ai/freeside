package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func readHostSetupToken(stateDir, name string) (runnerio.SetupToken, error) {
	hostTokens, err := claudetoken.OpenReadOnly(daemoncompose.ClaudeTokenStoreDir(stateDir))
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("host token store: %w", err)
	}
	entry, err := hostTokens.Read(name)
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("host token entry %q: %w", name, err)
	}
	token, err := runnerio.NewSetupToken(entry.Token)
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("host token entry %q: %w", name, err)
	}
	return token, nil
}

func hostSetupTokenDigest(stateDir string) func(context.Context, string) (domain.Digest, error) {
	return func(_ context.Context, name string) (domain.Digest, error) {
		hostTokens, err := claudetoken.OpenReadOnly(daemoncompose.ClaudeTokenStoreDir(stateDir))
		if err != nil {
			return "", fmt.Errorf("host token store: %w", err)
		}
		entry, err := hostTokens.Read(name)
		if errors.Is(err, claudetoken.ErrAbsent) {
			return "", fmt.Errorf("host token entry %q: %w; a token held only in a container volume can't be adopted, "+
				"so enroll the account with freesided auth add -client %s", name, err, domain.HarnessClientClaudeCode)
		}
		if err != nil {
			return "", fmt.Errorf("host token entry %q: %w", name, err)
		}
		if _, err := runnerio.NewSetupToken(entry.Token); err != nil {
			return "", fmt.Errorf("host token entry %q: %w", name, err)
		}
		return entry.TokenDigest, nil
	}
}
