package daemoncompose

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func nativeCodexReviewer(cfg ClaudeDriverConfig) bool {
	return cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewAuthMode == runnerio.CodexAuthSubscription &&
		cfg.ReviewInputRoot != "" && cfg.Cordon.CodexCLI != "" && cfg.Cordon.CodexCLISHA256 != ""
}
