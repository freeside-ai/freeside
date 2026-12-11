package daemoncompose

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

func antigravityReviewProvider(t *testing.T) ward.RoutedReviewProvider {
	t.Helper()
	provider, ok := ward.LookupRoutedReviewProvider(domain.HarnessClientAntigravityCLI)
	if !ok || provider.Vendor != domain.AgentVendorAntigravity || !provider.AcceptsAuthMode(runnerio.CodexAuthCLIHeld) {
		t.Fatalf("Antigravity routed provider = %+v, %v", provider, ok)
	}
	return provider
}

func TestAntigravityReviewEndpointsAreTheCLIHeldHostsWithoutTelemetry(t *testing.T) {
	t.Parallel()
	got := RoutedReviewEndpoints(antigravityReviewProvider(t), runnerio.CodexAuthCLIHeld)
	if !slices.Equal(got, ward.AntigravityReviewEndpoints()) || len(got) == 0 {
		t.Fatalf("endpoints = %q, want the CLI-held hosts", got)
	}
	if slices.Contains(got, "play.googleapis.com:443") {
		t.Fatalf("endpoints = %q admit the telemetry host", got)
	}
}

func TestAntigravityReviewConfigSetsNoCredentialFloor(t *testing.T) {
	t.Parallel()
	got := RoutedReviewConfig(antigravityReviewProvider(t), ward.CodexReviewConfig{Model: "gemini-3-pro"})
	if got.AccessTokenLifetimeFloor != 0 || got.AccessTokenRefreshThreshold != 0 || got.Model != "gemini-3-pro" {
		t.Fatalf("config = %+v, want no floor", got)
	}
}

func TestOnlyTheAntigravityReviewGetsTheCLIHeldHomeGate(t *testing.T) {
	t.Parallel()
	gate := &wardstore.Leaser{}
	if routedCLIHeldHome(antigravityReviewProvider(t), gate) == nil {
		t.Fatal("the Antigravity review has no CLI-held home gate")
	}
	for _, client := range []domain.HarnessClientKind{domain.HarnessClientClaudeCode, domain.HarnessClientCodexCLI} {
		provider, _ := ward.LookupRoutedReviewProvider(client)
		if routedCLIHeldHome(provider, gate) != nil {
			t.Fatalf("the %s review was given the CLI-held home gate", client)
		}
	}
}

func TestAntigravityReviewSourceTakesItsOwnLifecycle(t *testing.T) {
	t.Parallel()
	_, err := newRoutedReviewSource(antigravityReviewProvider(t), ward.CodexReviewSourceConfig{
		Now: func() time.Time { return time.Time{} },
	}, nil, nil)
	if err == nil || strings.Contains(err.Error(), "no routed review provider") {
		t.Fatalf("Antigravity source with no lifecycle = %v, want the source's own refusal", err)
	}
}
