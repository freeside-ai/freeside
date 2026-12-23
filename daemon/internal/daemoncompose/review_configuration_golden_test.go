package daemoncompose

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestReviewConfigurationDigestsGolden(t *testing.T) {
	t.Parallel()

	reviewConfig := func(
		harness domain.HarnessClientKind, mode runnerio.CodexAuthMode, model, effort string,
	) ClaudeDriverConfig {
		return ClaudeDriverConfig{
			ReviewProvider:        mustRoutedReviewProvider(harness),
			ReviewImage:           "registry.example/review@sha256:" + strings.Repeat("1", 64),
			ExporterImage:         "registry.example/exporter@sha256:" + strings.Repeat("2", 64),
			ReviewInputRoot:       "/review-input",
			ReviewWorkspaceSizeMB: 2048,
			ReviewAuthMode:        mode, ReviewAuthIdentityID: "identity-reviewer", ReviewCostOwner: "owner",
			ReviewModel: model, ReviewReasoningEffort: effort,
		}
	}
	nativeCodex := reviewConfig(domain.HarnessClientCodexCLI, runnerio.CodexAuthSubscription, "gpt-5.5", "high")
	nativeCodex.Cordon.CodexCLI = "/opt/codex/bin/codex"
	nativeCodex.Cordon.CodexCLISHA256 = strings.Repeat("3", 64)

	type digest struct {
		Reviewer string        `json:"reviewer"`
		Digest   domain.Digest `json:"digest"`
	}
	var digests []digest
	for _, reviewer := range []struct {
		name string
		cfg  ClaudeDriverConfig
	}{
		{"claude", reviewConfig(domain.HarnessClientClaudeCode, runnerio.CodexAuthSetupToken, "claude-opus-4-8", "high")},
		{"codex image subscription", reviewConfig(domain.HarnessClientCodexCLI, runnerio.CodexAuthSubscription, "gpt-5.5", "high")},
		{"codex image API key", reviewConfig(domain.HarnessClientCodexCLI, runnerio.CodexAuthAPIKey, "gpt-5.5", "high")},
		{"codex native", nativeCodex},
		{"antigravity", reviewConfig(domain.HarnessClientAntigravityCLI, runnerio.CodexAuthCLIHeld, "gemini-3-pro", "high")},
	} {
		got, err := ClaudeReviewConfigurationDigest(reviewer.cfg)
		if err != nil {
			t.Fatalf("%s: %v", reviewer.name, err)
		}
		digests = append(digests, digest{reviewer.name, got})
	}

	shadow, err := ShadowReviewConfigurationDigests(ClaudeDriverConfig{
		ReviewInputRoot:             "/review-input",
		ExporterImage:               "registry.example/exporter@sha256:" + strings.Repeat("2", 64),
		ShadowReviewImage:           "registry.example/shadow@sha256:" + strings.Repeat("4", 64),
		ShadowReviewWorkspaceSizeMB: 1024,
		ShadowReviewModel:           "claude-opus-4-8", ShadowReviewReasoningEffort: "high",
		ShadowReviewAuthIdentityID: "identity-shadow", ShadowReviewCostOwner: "owner",
		ShadowReviewRate: 0.25,
	})
	if err != nil {
		t.Fatal(err)
	}
	digests = append(digests, digest{"shadow runtime", shadow.Runtime}, digest{"shadow approval", shadow.Approval})

	body, err := json.MarshalIndent(digests, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "review-configuration-digests", append(body, '\n'))
}
