package main

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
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
