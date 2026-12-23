package reviewjournal

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func testCodexReviewConfiguration() ReviewConfiguration {
	return ReviewConfiguration{
		Model: "gpt-5.2-codex", ReasoningEffort: "high",
		WorkspaceTarget:          "/workspace/project",
		ProviderEndpoints:        []string{"chatgpt.com:443"},
		ApprovedImage:            "example.test/codex@sha256:" + strings.Repeat("a", 64),
		ObserverImage:            "example.test/exporter@sha256:" + strings.Repeat("c", 64),
		AccessTokenLifetimeFloor: time.Hour,
	}
}

func testClaudeReviewConfiguration() ReviewConfiguration {
	return ReviewConfiguration{
		Model: "claude-opus-4-8", ReasoningEffort: "high",
		WorkspaceTarget:   "/workspace/project",
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ApprovedImage:     "example.test/claude@sha256:" + strings.Repeat("a", 64),
		ObserverImage:     "example.test/exporter@sha256:" + strings.Repeat("c", 64),
	}
}

func TestCodexReviewConfigurationDigestBindsEffectiveInputs(t *testing.T) {
	t.Parallel()
	cfg := testCodexReviewConfiguration()
	digest := func(
		config ReviewConfiguration,
		size int64,
		authMode runnerio.CodexAuthMode,
		identity domain.AuthIdentityID,
		costOwner string,
	) domain.Digest {
		t.Helper()
		got, err := CodexReviewConfigurationDigest(
			config, size, authMode, identity, costOwner,
		)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := digest(cfg, 64, runnerio.CodexAuthSubscription, "codex-reviewer", "subscription:owner")
	golden.Assert(t, "codex-review-configuration-digest", []byte(base+"\n"))
	reordered := cfg
	reordered.ProviderEndpoints = slices.Clone(cfg.ProviderEndpoints)
	slices.Reverse(reordered.ProviderEndpoints)
	if got := digest(reordered, 64, runnerio.CodexAuthSubscription, "codex-reviewer",
		"subscription:owner"); got != base {
		t.Fatalf("endpoint order changed digest: %q != %q", got, base)
	}
	mutated := cfg
	mutated.Model += "-different"
	if got := digest(mutated, 64, runnerio.CodexAuthSubscription, "codex-reviewer",
		"subscription:owner"); got == base {
		t.Fatal("model change did not change configuration digest")
	}
	if got := digest(cfg, 65, runnerio.CodexAuthSubscription, "codex-reviewer",
		"subscription:owner"); got == base {
		t.Fatal("workspace size change did not change configuration digest")
	}
	if got := digest(cfg, 64, runnerio.CodexAuthSubscription, "codex-reviewer",
		"different-owner"); got == base {
		t.Fatal("cost owner change did not change configuration digest")
	}
	envelope, err := newCodexReviewConfigurationEnvelope(
		CodexRoutedReview{}, cfg, 64, runnerio.CodexAuthSubscription, "codex-reviewer", "subscription:owner",
	)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*codexReviewConfigurationEnvelope){
		"command template": func(changed *codexReviewConfigurationEnvelope) {
			changed.CommandTemplateDigest += "-different"
		},
		"prompt protocol": func(changed *codexReviewConfigurationEnvelope) {
			changed.PromptProtocol += "-different"
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := envelope
			mutate(&changed)
			got, err := digestCodexReviewConfigurationEnvelope(changed)
			if err != nil {
				t.Fatal(err)
			}
			if got == base {
				t.Fatalf("%s change did not change configuration digest", name)
			}
		})
	}
}

func TestReviewLocationProtocolChangesConfiguration(t *testing.T) {
	t.Parallel()
	cfg := testCodexReviewConfiguration()
	for _, tc := range []struct {
		provider RoutedReview
		authMode runnerio.CodexAuthMode
		previous string
		current  string
	}{
		{CodexRoutedReview{}, runnerio.CodexAuthSubscription, "codex-production-review-prompt-v5", "codex-production-review-prompt-v6"},
		{ClaudeRoutedReview{}, runnerio.CodexAuthSetupToken, "claude-production-review-prompt-v3", "claude-production-review-prompt-v4"},
	} {
		t.Run(tc.provider.SourceLabel(), func(t *testing.T) {
			envelope, err := newCodexReviewConfigurationEnvelope(
				tc.provider, cfg, 64, tc.authMode, "codex-reviewer", "subscription:owner")
			if err != nil {
				t.Fatal(err)
			}
			if envelope.PromptProtocol != tc.current {
				t.Fatalf("prompt protocol = %q, want %q", envelope.PromptProtocol, tc.current)
			}
			current, err := digestCodexReviewConfigurationEnvelope(envelope)
			if err != nil {
				t.Fatal(err)
			}
			envelope.PromptProtocol = tc.previous
			previous, err := digestCodexReviewConfigurationEnvelope(envelope)
			if err != nil {
				t.Fatal(err)
			}
			if current == previous {
				t.Fatal("changed prompt protocol retained the previous configuration approval")
			}
		})
	}
}

func TestLookupRoutedReviewProviderRegistersEachHarnessProvider(t *testing.T) {
	t.Parallel()
	for _, want := range []struct {
		client domain.HarnessClientKind
		vendor domain.AgentVendor
		cli    string
		mode   runnerio.CodexAuthMode
		other  runnerio.CodexAuthMode
	}{
		{domain.HarnessClientCodexCLI, domain.AgentVendorCodex, "codex", runnerio.CodexAuthAPIKey, runnerio.CodexAuthSetupToken},
		{domain.HarnessClientClaudeCode, domain.AgentVendorClaude, "claude", runnerio.CodexAuthSetupToken, runnerio.CodexAuthSubscription},
		{domain.HarnessClientAntigravityCLI, domain.AgentVendorAntigravity, "agy", runnerio.CodexAuthCLIHeld, runnerio.CodexAuthAPIKey},
	} {
		got, ok := LookupRoutedReviewProvider(want.client)
		if !ok || got.HarnessClient != want.client || got.Vendor != want.vendor || got.CLI != want.cli ||
			!got.AcceptsAuthMode(want.mode) || got.AcceptsAuthMode(want.other) {
			t.Errorf("LookupRoutedReviewProvider(%q) = %+v, %t", want.client, got, ok)
		}
	}
	if _, ok := LookupRoutedReviewProvider(""); ok {
		t.Error("an unknown harness has a routed review provider")
	}
	if (RoutedReviewProvider{}).AcceptsAuthMode(runnerio.CodexAuthAPIKey) {
		t.Error("a zero routed provider accepts an auth mode")
	}
}

func TestRoutedReviewConfigurationDigestMatchesEachProvidersDigest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		client domain.HarnessClientKind
		cfg    ReviewConfiguration
		mode   runnerio.CodexAuthMode
		digest func(ReviewConfiguration, int64, runnerio.CodexAuthMode, domain.AuthIdentityID, string) (domain.Digest, error)
	}{
		{domain.HarnessClientCodexCLI, testCodexReviewConfiguration(), runnerio.CodexAuthSubscription, CodexReviewConfigurationDigest},
		{domain.HarnessClientClaudeCode, testClaudeReviewConfiguration(), runnerio.CodexAuthSetupToken, ClaudeReviewConfigurationDigest},
	} {
		routed, _ := LookupRoutedReviewProvider(c.client)
		got, err := routed.ConfigurationDigest(c.cfg, 64, c.mode, "reviewer", "subscription:owner")
		if err != nil {
			t.Fatal(err)
		}
		want, err := c.digest(c.cfg, 64, c.mode, "reviewer", "subscription:owner")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s routed digest = %s, want %s", c.client, got, want)
		}
	}
	if _, err := (RoutedReviewProvider{}).ConfigurationDigest(ReviewConfiguration{}, 64, runnerio.CodexAuthAPIKey, "", ""); err == nil {
		t.Error("a zero routed provider produced a configuration digest")
	}
}
