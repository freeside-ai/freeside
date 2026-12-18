package ward

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestCodexReviewHoldsAuthLeaseThroughContainerStart(t *testing.T) {
	t.Parallel()
	lifecycle, rt, cfg, launchSpec, _ := testCodexReviewLifecycle(t)
	leaser, ok := cfg.AuthStoreLeaser.(*fakeLeaser)
	if !ok {
		t.Fatal("test lifecycle has an unexpected auth leaser")
	}
	startedUnderLease := false
	rt.onStart = func(id string) error {
		if id == codexReviewContainerName(launchSpec.RunID) {
			if leaser.released {
				t.Fatal("Codex review container started after the auth lease was released")
			}
			startedUnderLease = true
		}
		return nil
	}
	launch, err := lifecycle.CodexReview(context.Background(), cfg, launchSpec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = launch.Close() })
	if !startedUnderLease || !leaser.released {
		t.Fatalf("started under lease = %t, released after start = %t", startedUnderLease, leaser.released)
	}
}

func TestCodexReviewReleaseFailureAfterStartReapsBeforeHandoff(t *testing.T) {
	t.Parallel()
	lifecycle, rt, cfg, launchSpec, journal := testCodexReviewLifecycle(t)
	leaser, ok := cfg.AuthStoreLeaser.(*fakeLeaser)
	if !ok {
		t.Fatal("test lifecycle has an unexpected auth leaser")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	releases := 0
	leaser.onRelease = func(
		domain.AuthIdentityID, domain.InvocationID, int64, time.Time,
	) error {
		releases++
		if releases == 1 {
			cancel()
			return errors.New("fixture: auth lease release unavailable")
		}
		leaser.released = true
		return nil
	}

	launch, err := lifecycle.CodexReview(ctx, cfg, launchSpec)
	if err == nil || launch != nil {
		t.Fatalf("CodexReview = (%#v, %v), want reaped release failure", launch, err)
	}
	if _, exists := rt.ctrs[codexReviewContainerName(launchSpec.RunID)]; exists {
		t.Fatal("release failure stranded the started Codex review container")
	}
	if journal.intent == nil || journal.intent.State != CodexReviewIntentClosed {
		t.Fatalf("intent after release failure = %#v, want closed", journal.intent)
	}
	if releases != 2 || !leaser.released {
		t.Fatalf("auth lease releases = %d, eventually released = %t", releases, leaser.released)
	}
}

func TestCodexReviewReenrollmentMarkerRefusesBeforeInputReads(t *testing.T) {
	t.Parallel()
	lifecycle, _, cfg, launch, _ := testCodexReviewLifecycle(t)
	cfg.AuthState = &fakeCodexAuthState{needs: true}
	if err := os.Remove(launch.AuthSnapshot); err != nil {
		t.Fatal(err)
	}

	_, err := lifecycle.codexReview(context.Background(), cfg, launch)
	if !errors.Is(err, credential.ErrCodexAuthNeedsReenrollment) {
		t.Fatalf("codexReview = %v, want identity-scoped fast refusal", err)
	}
}

func TestCodexReviewOutcomeFencePrecedesAuthRefresh(t *testing.T) {
	t.Parallel()
	lifecycle, _, cfg, launch, journal := testCodexReviewLifecycle(t)
	setCodexHostAuth(t, cfg, launch, "old-refresh", codexReviewEpoch.Add(30*time.Minute), codexReviewEpoch)
	refresher := &fakeCodexAuthRefresher{tokens: credential.CodexAuthRefreshTokens{
		AccessToken:  codexReviewJWT(t, codexReviewEpoch.Add(4*time.Hour)),
		RefreshToken: "new-refresh",
	}}
	leaser := &fakeLeaser{volume: launch.AuthSnapshot}
	cfg.AuthStoreLeaser = leaser
	cfg.AuthRefresher = refresher
	journal.outcomes = map[string]CodexReviewSourceOutcome{launch.RunID: {
		InvocationID: domain.InvocationID(launch.RunID),
		FailureClass: domain.ReviewFailureTransient, Failure: "already terminal",
	}}

	if _, err := lifecycle.codexReview(context.Background(), cfg, launch); err == nil {
		t.Fatal("terminal outcome allowed a second launch")
	}
	if refresher.calls != 0 || len(leaser.holders) != 0 {
		t.Fatalf("outcome fence followed auth mutation: provider %d, lease holders %v", refresher.calls, leaser.holders)
	}
}

func TestCodexReviewSubscriptionRequiresHostRefreshDependencies(t *testing.T) {
	t.Parallel()
	_, _, cfg, launch, _ := testCodexReviewLifecycle(t)
	for _, tc := range []struct {
		name   string
		remove func(*CodexReviewConfig)
	}{
		{"leaser", func(cfg *CodexReviewConfig) { cfg.AuthStoreLeaser = nil }},
		{"refresher", func(cfg *CodexReviewConfig) { cfg.AuthRefresher = nil }},
		{"state", func(cfg *CodexReviewConfig) { cfg.AuthState = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broken := cfg
			tc.remove(&broken)
			if err := validateCodexReviewLaunchStructure(codexReviewProvider{}, broken, launch); !errors.Is(err, ErrInvalidCodexReviewSpec) {
				t.Fatalf("validation = %v, want configuration refusal", err)
			}
		})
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
