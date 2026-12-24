package daemoncompose

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
)

const codexUsageScratchName = "codex-usage"

func codexUsageScratchParent(stateDir string) (string, error) {
	if stateDir == "" {
		return "", errors.New("resolve the Codex usage directory: the daemon's state directory is unset")
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return "", fmt.Errorf("resolve the Codex usage directory: %w", err)
	}
	return filepath.Join(abs, codexUsageScratchName), nil
}

func recoverCodexUsageScratch(stateDir string, logger *slog.Logger) {
	if stateDir == "" {
		return
	}
	parent, err := codexUsageScratchParent(stateDir)
	if err == nil {
		err = codex.RecoverUsageSnapshots(parent, logger)
	}
	if err != nil {
		logger.Warn("could not clear leftover Codex usage snapshots", "error", err)
	}
}
