package ward

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestCodexReviewProviderPinsVendorSnapshotNamesAndExpiringCredential(t *testing.T) {
	t.Parallel()
	p := codexReviewProvider{}
	if p.vendor() != domain.AgentVendorCodex {
		t.Errorf("vendor = %q, want %q", p.vendor(), domain.AgentVendorCodex)
	}
	if p.snapshotCredentialName() != "auth.json" || p.snapshotInstructionName() != "AGENTS.md" {
		t.Errorf("snapshot names = (%q, %q), want (auth.json, AGENTS.md)", p.snapshotCredentialName(), p.snapshotInstructionName())
	}
	if !p.requiresExpiringCredential() || (claudeReviewProvider{}).requiresExpiringCredential() {
		t.Error("only the Codex credential carries an access-token lifetime")
	}
}

func TestReviewProviderContainerEnvNamesNoCredentialVariable(t *testing.T) {
	t.Parallel()
	for _, p := range allReviewProviders() {
		for _, entry := range p.containerEnv() {
			name, _, _ := strings.Cut(entry, "=")
			for _, marker := range []string{"TOKEN", "KEY", "SECRET", "AUTH", "PASSWORD"} {
				if strings.Contains(name, marker) {
					t.Errorf("%s review container env carries credential-shaped %q", p.sourceLabel(), entry)
				}
			}
		}
	}
}

func TestCodexAPIKeyReviewLeaseIsANonNilNoOp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	strategy := codexCredentialStrategy{lc: &CodexReviewLifecycle{}}
	lease, err := strategy.acquireLease(ctx, CodexReviewConfig{}, CodexReviewLaunchSpec{AuthMode: CodexAuthAPIKey})
	if err != nil || lease == nil {
		t.Fatalf("acquireLease = %v, %v; want a non-nil lease", lease, err)
	}
	if err := lease.verifyStillAdmissible(ctx); err != nil {
		t.Fatalf("verifyStillAdmissible = %v, want nil for a no-refresh lease", err)
	}
	startCtx, cancel, err := lease.reserveStartAdmission(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if startCtx.Err() == nil || ctx.Err() != nil {
		t.Fatal("start context is not a cancelable child of the launch context")
	}
	for range 2 {
		if err := lease.release(ctx); err != nil {
			t.Fatalf("release = %v, want a repeatable no-op", err)
		}
	}
}

func TestCodexReviewLaunchAdmissionRefusesBeforeTheIntentIsRead(t *testing.T) {
	t.Parallel()
	lifecycle, rt, cfg, launch, journal := testCodexReviewLifecycle(t)
	cfg.AuthState = &fakeCodexAuthState{needs: true}
	journal.failGetIntent = errors.New("intent read reached")
	if _, err := lifecycle.codexReview(context.Background(), cfg, launch); !errors.Is(err, ErrCodexAuthNeedsReenrollment) {
		t.Fatalf("codexReview = %v, want the admission refusal before any intent read", err)
	}
	if journal.intent != nil || len(rt.calls) != 0 {
		t.Fatalf("intent %+v and runtime calls %q after a refused admission", journal.intent, rt.calls)
	}
}

func TestLookupRoutedReviewProviderRegistersEachHarnessProvider(t *testing.T) {
	t.Parallel()
	for _, want := range []struct {
		client domain.HarnessClientKind
		vendor domain.AgentVendor
		cli    string
		mode   CodexAuthMode
		other  CodexAuthMode
	}{
		{domain.HarnessClientCodexCLI, domain.AgentVendorCodex, "codex", CodexAuthAPIKey, CodexAuthSetupToken},
		{domain.HarnessClientClaudeCode, domain.AgentVendorClaude, "claude", CodexAuthSetupToken, CodexAuthSubscription},
		{domain.HarnessClientAntigravityCLI, domain.AgentVendorAntigravity, "agy", CodexAuthCLIHeld, CodexAuthAPIKey},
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
	if (RoutedReviewProvider{}).AcceptsAuthMode(CodexAuthAPIKey) {
		t.Error("a zero routed provider accepts an auth mode")
	}
}

func TestRoutedReviewConfigurationDigestMatchesEachProvidersDigest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		client domain.HarnessClientKind
		build  func(*testing.T) (CodexReviewConfig, CodexReviewSpec)
		digest func(CodexReviewConfig, int64, CodexAuthMode, domain.AuthIdentityID, string) (domain.Digest, error)
	}{
		{domain.HarnessClientCodexCLI, testCodexReview, CodexReviewConfigurationDigest},
		{domain.HarnessClientClaudeCode, testClaudeReview, ClaudeReviewConfigurationDigest},
	} {
		cfg, req := c.build(t)
		routed, _ := LookupRoutedReviewProvider(c.client)
		got, err := routed.ConfigurationDigest(cfg, 64, req.AuthMode, req.AuthIdentityID, "subscription:owner")
		if err != nil {
			t.Fatal(err)
		}
		want, err := c.digest(cfg, 64, req.AuthMode, req.AuthIdentityID, "subscription:owner")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s routed digest = %s, want %s", c.client, got, want)
		}
	}
	if _, err := (RoutedReviewProvider{}).ConfigurationDigest(CodexReviewConfig{}, 64, CodexAuthAPIKey, "", ""); err == nil {
		t.Error("a zero routed provider produced a configuration digest")
	}
}

func TestCodexReviewBindingRefusesHomeTargetsTheProviderDoesNotDerive(t *testing.T) {
	t.Parallel()
	cfg, req := testCodexReview(t)
	_, binding, err := BuildCodexReviewAgentSpec(cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := binding.validatePrepared(codexReviewProvider{}); err != nil {
		t.Fatalf("prepared binding rejected: %v", err)
	}
	home := binding
	home.HomeTarget = "/forged-home"
	config := binding
	config.CodexHomeTarget = "/forged-config"
	for _, forged := range []CodexReviewJournalBinding{home, config} {
		if err := forged.validatePrepared(codexReviewProvider{}); err == nil {
			t.Errorf("binding with home %q and config %q accepted", forged.HomeTarget, forged.CodexHomeTarget)
		}
	}
}
