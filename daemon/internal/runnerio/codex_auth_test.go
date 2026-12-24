package runnerio

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var codexReviewEpoch = time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)

func codexReviewJWT(t *testing.T, expires time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]int64{"exp": expires.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func TestNewCodexAccessSnapshotRefusesARefreshToken(t *testing.T) {
	t.Parallel()
	body := fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":%q,"refresh_token":"still-here"}}`,
		codexReviewJWT(t, codexReviewEpoch.Add(4*time.Hour)))
	if _, err := NewCodexAccessSnapshot(body); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Fatalf("NewCodexAccessSnapshot = %v, want a refusal", err)
	}
}

func codex0167HostAuthDocument(t *testing.T, refresh string, expires, lastRefresh time.Time) map[string]any {
	t.Helper()
	return map[string]any{
		"auth_mode": "chatgpt", "OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      "fixture-id-token",
			"access_token":  codexReviewJWT(t, expires),
			"refresh_token": refresh,
			"oauth_provenance": map[string]any{
				"issuer": "https://auth.openai.com", "client_id": "app_EMoamEEZ73f0CkXaXp7hrann",
			},
			"login_owner_id": "fixture-login-owner",
		},
		"last_refresh": lastRefresh.Format(time.RFC3339),
	}
}

func marshalCodexHostAuthDocument(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestInspectCodexHostAuthGatesCodex0167TokenMembers(t *testing.T) {
	t.Parallel()
	tokens := func(doc map[string]any) map[string]any { return doc["tokens"].(map[string]any) }
	provenance := func(doc map[string]any) map[string]any {
		return tokens(doc)["oauth_provenance"].(map[string]any)
	}
	tests := []struct {
		name    string
		refresh string
		mutate  func(map[string]any)
		refusal string
	}{
		{name: "codex 0.167 store", mutate: func(map[string]any) {}},
		{name: "issuer with trailing slash", mutate: func(doc map[string]any) {
			provenance(doc)["issuer"] = "https://auth.openai.com/"
		}},
		{name: "unknown top-level member", refusal: "unknown field", mutate: func(doc map[string]any) {
			doc["agent_identity"] = map[string]any{}
		}},
		{name: "unknown tokens member", refusal: "unknown field", mutate: func(doc map[string]any) {
			tokens(doc)["login_owner"] = "fixture-login-owner"
		}},
		{name: "unknown provenance member", refusal: "unknown field", mutate: func(doc map[string]any) {
			provenance(doc)["audience"] = "codex"
		}},
		{name: "empty issuer", refusal: "provenance is incomplete", mutate: func(doc map[string]any) {
			provenance(doc)["issuer"] = ""
		}},
		{name: "empty client id", refusal: "provenance is incomplete", mutate: func(doc map[string]any) {
			provenance(doc)["client_id"] = ""
		}},
		{name: "foreign issuer", refusal: "does not refresh against", mutate: func(doc map[string]any) {
			provenance(doc)["issuer"] = "https://auth.example.com"
		}},
		{name: "issuer with a path", refusal: "does not refresh against", mutate: func(doc map[string]any) {
			provenance(doc)["issuer"] = "https://auth.openai.com/tenant"
		}},
		{name: "foreign client id", refusal: "does not refresh against", mutate: func(doc map[string]any) {
			provenance(doc)["client_id"] = "app_foreign"
		}},
		{name: "refresh token aliased into login owner", refusal: "aliased", mutate: func(doc map[string]any) {
			tokens(doc)["login_owner_id"] = "owner-family-revoking"
		}},
		{name: "refresh token aliased into issuer", refresh: "auth.openai.com", refusal: "aliased", mutate: func(map[string]any) {}},
		{name: "refresh token aliased into client id", refresh: "EMoamEEZ73f0", refusal: "aliased", mutate: func(map[string]any) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refresh := tc.refresh
			if refresh == "" {
				refresh = "family-revoking"
			}
			doc := codex0167HostAuthDocument(t, refresh, codexReviewEpoch.Add(2*time.Hour), codexReviewEpoch)
			tc.mutate(doc)
			_, _, err := InspectCodexHostAuth(CodexAuthSubscription, marshalCodexHostAuthDocument(t, doc))
			switch {
			case tc.refusal == "" && err != nil:
				t.Fatalf("InspectCodexHostAuth = %v, want accepted", err)
			case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)):
				t.Fatalf("InspectCodexHostAuth = %v, want refusal containing %q", err, tc.refusal)
			}
		})
	}
}

func TestInspectCodexHostAuthRefusesNonCodexModes(t *testing.T) {
	t.Parallel()
	body := fmt.Appendf(nil, `{"OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":%q,"refresh_token":""}}`,
		codexReviewJWT(t, codexReviewEpoch.Add(2*time.Hour)))
	if _, _, err := InspectCodexHostAuth(CodexAuthSubscription, body); err != nil {
		t.Fatalf("Codex store refused under its own mode: %v", err)
	}
	for _, mode := range []CodexAuthMode{CodexAuthSetupToken, CodexAuthCLIHeld} {
		if _, _, err := InspectCodexHostAuth(mode, body); err == nil {
			t.Errorf("Codex parser accepted a store under %q", mode)
		}
	}
}

func TestInspectCodexHostAuthReportsNoExpiryForAnAPIKey(t *testing.T) {
	t.Parallel()
	body := []byte(`{"auth_mode":"api_key","OPENAI_API_KEY":"not-a-real-key","tokens":null}`)
	_, expires, err := InspectCodexHostAuth(CodexAuthAPIKey, body)
	if err != nil || expires != nil {
		t.Fatalf("InspectCodexHostAuth = %v, %v; want an API key with no access-token expiry", expires, err)
	}
}

func TestCodexAuthModeEnum(t *testing.T) {
	t.Parallel()
	for _, mode := range AllCodexAuthModes {
		if !mode.Valid() {
			t.Errorf("registered auth mode %q reports invalid", mode)
		}
	}
	if CodexAuthMode("").Valid() {
		t.Error("zero CodexAuthMode reports valid")
	}
}
