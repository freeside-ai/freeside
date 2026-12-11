package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestNewCodexAccessSnapshotRefusesARefreshToken(t *testing.T) {
	t.Parallel()
	body := fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":%q,"refresh_token":"still-here"}}`,
		codexReviewJWT(t, codexReviewEpoch.Add(4*time.Hour)))
	if _, err := NewCodexAccessSnapshot(body); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Fatalf("NewCodexAccessSnapshot = %v, want a refusal", err)
	}
}

func TestCordonedCodexAccessSnapshotRefreshesUnderTheLeaseAndHandsOutNoRefreshToken(t *testing.T) {
	t.Parallel()
	lifecycle, rt, cfg, launch, _ := testCodexReviewLifecycle(t)
	setCodexHostAuth(t, cfg, launch, "old-refresh", codexReviewEpoch.Add(90*time.Minute), codexReviewEpoch)
	leaser := &fakeLeaser{rt: rt, volume: launch.AuthSnapshot}
	cfg.AuthStoreLeaser = leaser
	cfg.AuthRefresher = &fakeCodexAuthRefresher{tokens: CodexAuthRefreshTokens{
		IDToken: "new-id", AccessToken: codexReviewJWT(t, codexReviewEpoch.Add(4*time.Hour)),
		RefreshToken: "new-refresh",
	}}
	cfg.AuthState = &fakeCodexAuthState{}
	cfg.AccessTokenLifetimeFloor, cfg.AccessTokenRefreshThreshold = time.Hour, 2*time.Hour
	auth := CordonedCodexAuth{
		WorkflowRunID: launch.WorkflowRunID, AuthMode: launch.AuthMode,
		AuthIdentityID: launch.AuthIdentityID, AuthSnapshot: launch.AuthSnapshot,
	}

	snapshot, err := lifecycle.CordonedCodexAccessSnapshot(context.Background(), cfg, auth)
	if err != nil {
		t.Fatalf("CordonedCodexAccessSnapshot = %v", err)
	}
	if !leaser.released {
		t.Fatal("the refresh lease was not released")
	}
	body := snapshot.Reveal()
	if bytes.Contains(body, []byte("new-refresh")) {
		t.Fatal("the access-only snapshot carries the refresh token")
	}
	if !snapshot.Expires().Equal(codexReviewEpoch.Add(4 * time.Hour)) {
		t.Fatalf("expires %s, want the refreshed token's", snapshot.Expires())
	}
	if fmt.Sprint(snapshot) != redactedCodexAccessSnapshot {
		t.Fatalf("the snapshot formats as %q", fmt.Sprint(snapshot))
	}

	ctx, cancel := context.WithDeadline(context.Background(), codexReviewEpoch.Add(3*time.Hour+time.Minute))
	defer cancel()
	if _, err := lifecycle.CordonedCodexAccessSnapshot(ctx, cfg, auth); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Fatalf("a token that expires before the deadline plus the floor = %v, want a refusal", err)
	}
	auth.AuthMode = CodexAuthAPIKey
	if _, err := lifecycle.CordonedCodexAccessSnapshot(context.Background(), cfg, auth); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Fatalf("an API-key identity = %v, want a refusal", err)
	}
}
