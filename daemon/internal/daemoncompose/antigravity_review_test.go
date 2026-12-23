package daemoncompose

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func antigravityReviewProvider(t *testing.T) reviewjournal.RoutedReviewProvider {
	t.Helper()
	provider, ok := reviewjournal.LookupRoutedReviewProvider(domain.HarnessClientAntigravityCLI)
	if !ok || provider.Vendor != domain.AgentVendorAntigravity || !provider.AcceptsAuthMode(runnerio.CodexAuthCLIHeld) {
		t.Fatalf("Antigravity routed provider = %+v, %v", provider, ok)
	}
	return provider
}

func TestAntigravityReviewEndpointsAreTheCLIHeldHostsWithoutTelemetry(t *testing.T) {
	t.Parallel()
	got := RoutedReviewEndpoints(antigravityReviewProvider(t), runnerio.CodexAuthCLIHeld)
	if len(got) == 0 || !slices.IsSorted(got) {
		t.Fatalf("endpoints = %q, want the CLI-held hosts in order", got)
	}
	if slices.Contains(got, "play.googleapis.com:443") {
		t.Fatalf("endpoints = %q admit the telemetry host", got)
	}
}

func TestAntigravityReviewConfigSetsNoCredentialFloor(t *testing.T) {
	t.Parallel()
	got := RoutedReviewConfig(antigravityReviewProvider(t), reviewjournal.ReviewConfiguration{Model: "gemini-3-pro"})
	if got.AccessTokenLifetimeFloor != 0 || got.AccessTokenRefreshThreshold != 0 || got.Model != "gemini-3-pro" {
		t.Fatalf("config = %+v, want no floor", got)
	}
}

func TestAntigravityReviewConfigurationDigestCoversTheLaunchAndNoImage(t *testing.T) {
	t.Parallel()
	cfg := ClaudeDriverConfig{
		ReviewProvider: antigravityReviewProvider(t), ReviewAuthMode: runnerio.CodexAuthCLIHeld,
		ReviewModel: "gemini-4-neon-high", ReviewReasoningEffort: "high",
		ReviewAuthIdentityID: "google-main", ReviewCostOwner: "operator", ReviewImage: "example.test/agy:old",
	}
	digest := func(change func(*ClaudeDriverConfig)) domain.Digest {
		t.Helper()
		changed := cfg
		change(&changed)
		got, err := ClaudeReviewConfigurationDigest(changed)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := digest(func(*ClaudeDriverConfig) {})
	if got := digest(func(c *ClaudeDriverConfig) { c.ReviewImage = "" }); got != base {
		t.Fatal("an image nothing runs changed the digest")
	}
	for name, change := range map[string]func(*ClaudeDriverConfig){
		"model":    func(c *ClaudeDriverConfig) { c.ReviewModel = "gemini-4-neon-low" },
		"effort":   func(c *ClaudeDriverConfig) { c.ReviewReasoningEffort = "low" },
		"identity": func(c *ClaudeDriverConfig) { c.ReviewAuthIdentityID = "google-other" },
		"payer":    func(c *ClaudeDriverConfig) { c.ReviewCostOwner = "someone" },
	} {
		if digest(change) == base {
			t.Errorf("the digest ignores the %s", name)
		}
	}
	cfg.ReviewAuthMode = runnerio.CodexAuthSubscription
	if _, err := ClaudeReviewConfigurationDigest(cfg); err == nil {
		t.Fatal("digested an Antigravity reviewer with no CLI-held sign-in")
	}
}
