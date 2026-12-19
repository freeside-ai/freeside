package daemoncompose

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func nativeCodexConfig() ClaudeDriverConfig {
	return ClaudeDriverConfig{
		ReviewProvider:  mustRoutedReviewProvider(domain.HarnessClientCodexCLI),
		ReviewInputRoot: "/var/freeside/review-inputs", ReviewAuthMode: runnerio.CodexAuthSubscription,
		ReviewModel: "gpt-codex", ReviewReasoningEffort: "high",
		ReviewAuthIdentityID: "auth-codex-owner", ReviewCostOwner: "subscription:owner",
		ReviewImage:           "ghcr.io/x/codex@sha256:" + strings.Repeat("c", 64),
		ExporterImage:         "ghcr.io/x/exporter@sha256:" + strings.Repeat("b", 64),
		ReviewWorkspaceSizeMB: 8192,
		Cordon:                cordon.BackendConfig{CodexCLI: "/opt/codex", CodexCLISHA256: strings.Repeat("1", 64)},
	}
}

func TestTheNativeCodexReviewDigestCoversTheLaunchAndNoImage(t *testing.T) {
	t.Parallel()
	digest := func(change func(*ClaudeDriverConfig)) domain.Digest {
		t.Helper()
		cfg := nativeCodexConfig()
		change(&cfg)
		got, err := ClaudeReviewConfigurationDigest(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := digest(func(*ClaudeDriverConfig) {})
	for name, change := range map[string]func(*ClaudeDriverConfig){
		"review image":   func(c *ClaudeDriverConfig) { c.ReviewImage = "" },
		"exporter image": func(c *ClaudeDriverConfig) { c.ExporterImage = "" },
		"workspace size": func(c *ClaudeDriverConfig) { c.ReviewWorkspaceSizeMB = 1 },
		"pin path":       func(c *ClaudeDriverConfig) { c.Cordon.CodexCLI = "/elsewhere/codex" },
	} {
		if digest(change) != base {
			t.Errorf("the %s, which names no part of the launch, changed the digest", name)
		}
	}
	for name, change := range map[string]func(*ClaudeDriverConfig){
		"pinned build":   func(c *ClaudeDriverConfig) { c.Cordon.CodexCLISHA256 = strings.Repeat("2", 64) },
		"model":          func(c *ClaudeDriverConfig) { c.ReviewModel = "gpt-codex-mini" },
		"effort":         func(c *ClaudeDriverConfig) { c.ReviewReasoningEffort = "low" },
		"identity":       func(c *ClaudeDriverConfig) { c.ReviewAuthIdentityID = "auth-codex-other" },
		"payer":          func(c *ClaudeDriverConfig) { c.ReviewCostOwner = "subscription:other" },
		"image reviewer": func(c *ClaudeDriverConfig) { c.Cordon = cordon.BackendConfig{} },
	} {
		if digest(change) == base {
			t.Errorf("the digest ignores the %s", name)
		}
	}
}
