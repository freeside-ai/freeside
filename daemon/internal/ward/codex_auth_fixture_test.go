package ward

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type codexAuthRoundTripFunc func(*http.Request) (*http.Response, error)

func (f codexAuthRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type fakeCodexAuthRefresher struct {
	calls  int
	input  string
	tokens credential.CodexAuthRefreshTokens
	err    error
}

func (f *fakeCodexAuthRefresher) RefreshCodexAuth(
	_ context.Context, refreshToken string,
) (credential.CodexAuthRefreshTokens, error) {
	f.calls++
	f.input = refreshToken
	return f.tokens, f.err
}

type fakeCodexAuthState struct {
	needs      bool
	checks     int
	marks      int
	markedRun  domain.RunID
	markedID   domain.AuthIdentityID
	markCtxErr error
	err        error
}

func (s *fakeCodexAuthState) NeedsCodexAuthReenrollment(
	_ context.Context, _ domain.AuthIdentityID,
) (bool, error) {
	s.checks++
	return s.needs, s.err
}

func (s *fakeCodexAuthState) MarkCodexAuthNeedsReenrollment(
	ctx context.Context, runID domain.RunID, id domain.AuthIdentityID,
) error {
	s.marks++
	s.markedRun = runID
	s.markedID = id
	s.markCtxErr = ctx.Err()
	if s.err == nil {
		s.needs = true
	}
	return s.err
}

func codexHostAuthBody(
	t *testing.T, refresh string, expires, lastRefresh time.Time,
) []byte {
	t.Helper()
	return marshalCodexHostAuthDocument(t, codexHostAuthDocument(t, refresh, expires, lastRefresh))
}

func codexHostAuthDocument(
	t *testing.T, refresh string, expires, lastRefresh time.Time,
) map[string]any {
	t.Helper()
	return map[string]any{
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token": "fixture-id-token", "access_token": codexReviewJWT(t, expires),
			"refresh_token": refresh,
		},
		"last_refresh": lastRefresh.Format(time.RFC3339Nano),
	}
}

func codex0167HostAuthDocument(
	t *testing.T, refresh string, expires, lastRefresh time.Time,
) map[string]any {
	t.Helper()
	doc := codexHostAuthDocument(t, refresh, expires, lastRefresh)
	tokens := doc["tokens"].(map[string]any)
	tokens["oauth_provenance"] = codex0167Provenance()
	tokens["login_owner_id"] = "fixture-login-owner"
	return doc
}

func marshalCodexHostAuthDocument(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func codexAuthTokenMembers(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var doc struct {
		Tokens map[string]any `json:"tokens"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Tokens
}

func assertCodex0167TokenMembers(t *testing.T, body []byte) {
	t.Helper()
	members := codexAuthTokenMembers(t, body)
	if !reflect.DeepEqual(members["oauth_provenance"], codex0167Provenance()) ||
		members["login_owner_id"] != "fixture-login-owner" {
		t.Fatalf("Codex 0.167 token members = provenance %v, login owner %v; want unchanged",
			members["oauth_provenance"], members["login_owner_id"])
	}
}

func setCodexHostAuth(
	t *testing.T, cfg CodexReviewConfig, launch CodexReviewLaunchSpec,
	refresh string, expires, lastRefresh time.Time,
) {
	t.Helper()
	body := codexHostAuthBody(t, refresh, expires, lastRefresh)
	if err := os.WriteFile(launch.AuthSnapshot, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readCodexReviewInput(
		cfg.InputRoot, launch.AuthSnapshot, maxCodexAuthSnapshotBytes,
	); err != nil {
		t.Fatalf("test host auth hardening: %v", err)
	}
}

func codex0167Provenance() map[string]any {
	return map[string]any{
		"issuer": "https://auth.openai.com", "client_id": "app_EMoamEEZ73f0CkXaXp7hrann",
	}
}
