package daemoncompose

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const wardScratchDirName = "ward-scratch"

func wardScratchDir(stateDir string) (string, error) {
	if stateDir == "" {
		return "", errors.New("resolve ward scratch parent: state directory is unset")
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return "", fmt.Errorf("resolve ward scratch parent: %w", err)
	}
	return filepath.Join(abs, wardScratchDirName), nil
}

func prepareWardScratch(stateDir string, logger *slog.Logger) (string, error) {
	parent, err := wardScratchDir(stateDir)
	if err != nil {
		return "", err
	}
	if err := ward.PrepareScratchParent(parent, logger); err != nil {
		return "", err
	}
	return parent, nil
}
