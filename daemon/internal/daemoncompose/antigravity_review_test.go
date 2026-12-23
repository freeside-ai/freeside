package daemoncompose

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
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
	got := RoutedReviewConfig(antigravityReviewProvider(t), ward.CodexReviewConfig{Model: "gemini-3-pro"})
	if got.AccessTokenLifetimeFloor != 0 || got.AccessTokenRefreshThreshold != 0 || got.Model != "gemini-3-pro" {
		t.Fatalf("config = %+v, want no floor", got)
	}
}

func TestAReviewerWithNoContainerRefusesAWardedReview(t *testing.T) {
	t.Parallel()
	for client, cfg := range map[domain.HarnessClientKind]ClaudeDriverConfig{
		domain.HarnessClientAntigravityCLI: {ReviewProvider: antigravityReviewProvider(t)},
		domain.HarnessClientCodexCLI:       nativeCodexConfig(),
	} {
		source, err := newWardedReviewSource(cfg, ward.CodexReviewSourceConfig{
			Journal: wardReviewIntentStub{err: ward.ErrCodexReviewIntentNotFound},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := source.(noWardedReview); !ok {
			t.Fatalf("%s source = %T, want the refusal", client, source)
		}
		id := domain.InvocationID("review-warded")
		requestErr := source.RequestReview(t.Context(), id, exec.ReviewRequest{})
		_, inspectErr := source.Inspect(t.Context(), id)
		authorityErr := source.(noWardedReview).VerifyRequestAuthority(t.Context(), id, "")
		for _, err := range []error{requestErr, inspectErr, authorityErr} {
			if exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureConfiguration ||
				!errors.Is(err, domain.ErrWardRetired) ||
				!strings.Contains(err.Error(), string(client)) {
				t.Fatalf("a warded %s review = %v, want a configuration refusal naming the client and the retirement", client, err)
			}
		}
	}
}

type wardReviewIntentStub struct {
	ward.CodexReviewJournal
	state ward.CodexReviewIntentState
	err   error
}

func (s wardReviewIntentStub) GetCodexReviewIntent(
	context.Context, string,
) (ward.CodexReviewLaunchIntent, error) {
	return ward.CodexReviewLaunchIntent{State: s.state}, s.err
}

func TestAnOpenWardAntigravityReviewIsNeverReportedEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		journal wardReviewIntentStub
		ended   bool
	}{
		"never launched": {wardReviewIntentStub{err: ward.ErrCodexReviewIntentNotFound}, true},
		"closed":         {wardReviewIntentStub{state: ward.CodexReviewIntentClosed}, true},
		"started":        {wardReviewIntentStub{state: ward.CodexReviewIntentStarted}, false},
		"unreadable":     {wardReviewIntentStub{err: errors.New("read failed")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, err := newWardedReviewSource(
				ClaudeDriverConfig{ReviewProvider: antigravityReviewProvider(t)}, ward.CodexReviewSourceConfig{Journal: test.journal}, nil)
			if err != nil {
				t.Fatal(err)
			}
			refusal := source.(noWardedReview)
			neverLaunched := errors.Is(test.journal.err, ward.ErrCodexReviewIntentNotFound)
			if _, err := refusal.Inspect(t.Context(), "review-warded"); errors.Is(err, domain.ErrWardRetired) != neverLaunched {
				t.Fatalf("inspect = %v, want ErrWardRetired only for a review that never launched", err)
			}
			for _, err := range []error{
				refusal.CancelReview(t.Context(), "review-warded"),
				refusal.AbortRecoveredReview(t.Context(), "review-warded"),
			} {
				if test.ended && err != nil {
					t.Fatalf("a review with nothing running = %v, want ended", err)
				}
				if !test.ended && exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureTransient {
					t.Fatalf("a review that may still run = %v, want a transient refusal", err)
				}
			}
		})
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
