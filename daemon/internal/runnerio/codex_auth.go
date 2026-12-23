package runnerio

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	MaxCodexAuthSnapshotBytes   = 1 << 20
	CodexAuthRefreshIssuer      = "https://auth.openai.com"
	CodexAuthRefreshEndpoint    = CodexAuthRefreshIssuer + "/oauth/token"
	CodexAuthRefreshClientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	RedactedCodexAccessSnapshot = "[Codex access snapshot]"
)

var ErrInvalidCodexReviewSpec = errors.New("invalid codex review spec")

type CodexAuthMode string

const (
	CodexAuthSubscription CodexAuthMode = "subscription"
	CodexAuthAPIKey       CodexAuthMode = "api_key"
	CodexAuthSetupToken   CodexAuthMode = "setup_token"
	CodexAuthCLIHeld      CodexAuthMode = "cli_held"
)

var AllCodexAuthModes = []CodexAuthMode{
	CodexAuthSubscription, CodexAuthAPIKey, CodexAuthSetupToken, CodexAuthCLIHeld,
}

func (m CodexAuthMode) Valid() bool {
	switch m {
	case CodexAuthSubscription, CodexAuthAPIKey, CodexAuthSetupToken, CodexAuthCLIHeld:
		return true
	default:
		return false
	}
}

type CodexAccessSnapshot struct {
	body    []byte
	expires time.Time
}

func NewCodexAccessSnapshot(body []byte) (CodexAccessSnapshot, error) {
	expires, err := InspectCodexAuthSnapshot(CodexAuthSubscription, body)
	if err != nil {
		return CodexAccessSnapshot{}, fmt.Errorf("%w: access-only snapshot: %w", ErrInvalidCodexReviewSpec, err)
	}
	if expires == nil {
		return CodexAccessSnapshot{}, fmt.Errorf("%w: access-only snapshot names no access token expiry", ErrInvalidCodexReviewSpec)
	}
	return CodexAccessSnapshot{body: bytes.Clone(body), expires: *expires}, nil
}

func (s CodexAccessSnapshot) Reveal() []byte     { return bytes.Clone(s.body) }
func (s CodexAccessSnapshot) Expires() time.Time { return s.expires }
func (s CodexAccessSnapshot) IsZero() bool       { return len(s.body) == 0 }

func (CodexAccessSnapshot) String() string   { return RedactedCodexAccessSnapshot }
func (CodexAccessSnapshot) GoString() string { return RedactedCodexAccessSnapshot }

func (CodexAccessSnapshot) Format(f fmt.State, _ rune) {
	io.WriteString(f, RedactedCodexAccessSnapshot) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (CodexAccessSnapshot) MarshalText() ([]byte, error) {
	return []byte(RedactedCodexAccessSnapshot), nil
}

type CodexAuthTokens struct {
	IDToken         string                    `json:"id_token"`
	AccessToken     string                    `json:"access_token"`
	RefreshToken    *string                   `json:"refresh_token"`
	AccountID       *string                   `json:"account_id,omitempty"`
	OAuthProvenance *CodexAuthOAuthProvenance `json:"oauth_provenance,omitempty"`
	LoginOwnerID    *string                   `json:"login_owner_id,omitempty"`
}

type CodexAuthOAuthProvenance struct {
	Issuer   string `json:"issuer"`
	ClientID string `json:"client_id"`
}

type CodexAuthFile struct {
	AuthMode     string           `json:"auth_mode,omitempty"`
	OpenAIAPIKey *string          `json:"OPENAI_API_KEY"`
	Tokens       *CodexAuthTokens `json:"tokens"`
	LastRefresh  json.RawMessage  `json:"last_refresh,omitempty"`
}

func InspectCodexAuthSnapshot(mode CodexAuthMode, body []byte) (*time.Time, error) {
	auth, expires, err := InspectCodexHostAuth(mode, body)
	if err != nil {
		return nil, err
	}
	if mode == CodexAuthSubscription && auth.Tokens != nil && auth.Tokens.RefreshToken != nil &&
		*auth.Tokens.RefreshToken != "" {
		return nil, errors.New("subscription snapshot carries a refresh token")
	}
	return expires, nil
}

func InspectCodexHostAuth(
	mode CodexAuthMode, body []byte,
) (CodexAuthFile, *time.Time, error) {
	var auth CodexAuthFile
	if err := strictjson.Decode(
		body, &auth, strictjson.TolerateInvalidUTF8, strictjson.Limit(MaxCodexAuthSnapshotBytes),
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return CodexAuthFile{}, nil, errors.New("auth.json carries trailing content")
		}
		return CodexAuthFile{}, nil, errors.New("auth.json is malformed or carries an unknown field")
	}
	if len(auth.LastRefresh) != 0 && !bytes.Equal(auth.LastRefresh, []byte("null")) {
		var refreshed time.Time
		if err := json.Unmarshal(auth.LastRefresh, &refreshed); err != nil || refreshed.IsZero() {
			return CodexAuthFile{}, nil, errors.New("auth.json last_refresh is not an instant or null")
		}
	}
	switch mode {
	case CodexAuthSubscription:
		if auth.AuthMode != "" && auth.AuthMode != "chatgpt" {
			return CodexAuthFile{}, nil, errors.New("auth.json mode is not chatgpt")
		}
		if auth.OpenAIAPIKey != nil && *auth.OpenAIAPIKey != "" {
			return CodexAuthFile{}, nil, errors.New("subscription snapshot also carries an API key")
		}
		if auth.Tokens == nil || auth.Tokens.AccessToken == "" {
			return CodexAuthFile{}, nil, errors.New("subscription snapshot carries no access token")
		}
		if auth.Tokens.RefreshToken == nil {
			return CodexAuthFile{}, nil, errors.New("subscription snapshot carries no explicit refresh-token field")
		}
		if codexAuthRefreshTokenAliased(auth.Tokens) {
			return CodexAuthFile{}, nil, errors.New("subscription refresh token is aliased into an agent-visible field")
		}
		if err := checkCodexAuthOAuthProvenance(auth.Tokens.OAuthProvenance); err != nil {
			return CodexAuthFile{}, nil, err
		}
		expires, err := JWTExpiry(auth.Tokens.AccessToken)
		if err != nil {
			return CodexAuthFile{}, nil, err
		}
		return auth, &expires, nil
	case CodexAuthAPIKey:
		if auth.AuthMode != "" && auth.AuthMode != "apikey" && auth.AuthMode != "api_key" {
			return CodexAuthFile{}, nil, errors.New("auth.json mode is not API key")
		}
		if auth.OpenAIAPIKey == nil || *auth.OpenAIAPIKey == "" {
			return CodexAuthFile{}, nil, errors.New("API-key snapshot carries no key")
		}
		if auth.Tokens != nil {
			return CodexAuthFile{}, nil, errors.New("API-key snapshot also carries token credentials")
		}
		return auth, nil, nil
	case CodexAuthSetupToken:
		return CodexAuthFile{}, nil, errors.New("setup-token auth is not a Codex host-auth mode")
	case CodexAuthCLIHeld:
		return CodexAuthFile{}, nil, errors.New("CLI-held auth is not a Codex host-auth mode")
	}
	return CodexAuthFile{}, nil, errors.New("unsupported auth mode")
}

func checkCodexAuthOAuthProvenance(provenance *CodexAuthOAuthProvenance) error {
	if provenance == nil {
		return nil
	}
	if provenance.Issuer == "" || provenance.ClientID == "" {
		return errors.New("auth.json OAuth provenance is incomplete")
	}
	if strings.TrimRight(provenance.Issuer, "/") != CodexAuthRefreshIssuer ||
		provenance.ClientID != CodexAuthRefreshClientID {
		return errors.New("auth.json OAuth provenance names an authority Freeside does not refresh against")
	}
	return nil
}

func codexAuthRefreshTokenAliased(tokens *CodexAuthTokens) bool {
	if tokens == nil || tokens.RefreshToken == nil || *tokens.RefreshToken == "" {
		return false
	}
	return CodexAuthTokensExpose(tokens, *tokens.RefreshToken)
}

func CodexAuthTokensExpose(tokens *CodexAuthTokens, secret string) bool {
	if tokens == nil || secret == "" {
		return false
	}
	if strings.Contains(tokens.IDToken, secret) || strings.Contains(tokens.AccessToken, secret) {
		return true
	}
	if tokens.AccountID != nil && strings.Contains(*tokens.AccountID, secret) {
		return true
	}
	if tokens.LoginOwnerID != nil && strings.Contains(*tokens.LoginOwnerID, secret) {
		return true
	}
	return tokens.OAuthProvenance != nil &&
		(strings.Contains(tokens.OAuthProvenance.Issuer, secret) ||
			strings.Contains(tokens.OAuthProvenance.ClientID, secret))
}

func JWTExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("access token is not a compact JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, errors.New("access token payload is not base64url")
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var claims map[string]any
	if err := dec.Decode(&claims); err != nil {
		return time.Time{}, errors.New("access token payload is not JSON")
	}
	exp, ok := claims["exp"].(json.Number)
	if !ok {
		return time.Time{}, errors.New("access token carries no numeric exp claim")
	}
	seconds, err := exp.Int64()
	if err != nil || seconds <= 0 {
		return time.Time{}, errors.New("access token exp claim is invalid")
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func CodexAuthRefreshThreshold(lifetimeFloor, refreshThreshold time.Duration) time.Duration {
	if refreshThreshold != 0 {
		return refreshThreshold
	}
	return 2 * lifetimeFloor
}
