package daemoncompose

import (
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
)

const claudeTokensDir = "claude-tokens"

func ClaudeTokenStoreDir(stateDir string) string {
	return filepath.Join(stateDir, claudeTokensDir)
}

func openClaudeTokenStore(stateDir string) (*claudetoken.Store, error) {
	if stateDir == "" {
		return nil, nil
	}
	return claudetoken.Open(ClaudeTokenStoreDir(stateDir))
}
