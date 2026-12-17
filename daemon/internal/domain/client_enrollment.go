package domain

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type ClientEnrollment struct {
	ID                           ClientEnrollmentID `json:"id"`
	AuthIdentityID               AuthIdentityID     `json:"auth_identity_id"`
	HarnessClient                HarnessClientKind  `json:"harness_client"`
	Route                        string             `json:"route"`
	AuthMethod                   AuthMethod         `json:"auth_method"`
	CredentialMode               CredentialMode     `json:"credential_mode"`
	RefreshStrategy              RefreshStrategy    `json:"refresh_strategy"`
	SupportsReadOnlyAuthSnapshot bool               `json:"supports_read_only_auth_snapshot"`
	AccountBinding               string             `json:"account_binding"`
}

func (e ClientEnrollment) Validate() error {
	if e.ID == "" {
		return fmt.Errorf("client enrollment id: %w", ErrEmptyID)
	}
	if e.AuthIdentityID == "" {
		return fmt.Errorf("client enrollment %s auth_identity_id: %w", e.ID, ErrEmptyID)
	}
	if !e.HarnessClient.valid() {
		return fmt.Errorf("client enrollment %s harness_client %q: %w", e.ID, e.HarnessClient, ErrInvalidHarnessClientKind)
	}
	if e.Route == "" {
		return fmt.Errorf("client enrollment %s route: %w", e.ID, ErrEmptyField)
	}
	if !e.AuthMethod.valid() {
		return fmt.Errorf("client enrollment %s auth_method %q: %w", e.ID, e.AuthMethod, ErrInvalidAuthMethod)
	}
	if !e.CredentialMode.valid() {
		return fmt.Errorf("client enrollment %s credential_mode %q: %w", e.ID, e.CredentialMode, ErrInvalidCredentialMode)
	}
	if !e.RefreshStrategy.valid() {
		return fmt.Errorf("client enrollment %s refresh_strategy %q: %w", e.ID, e.RefreshStrategy, ErrInvalidRefreshStrategy)
	}
	if e.AccountBinding == "" {
		return fmt.Errorf("client enrollment %s account_binding: %w", e.ID, ErrEmptyField)
	}
	if (e.HarnessClient == HarnessClientAntigravityCLI) != (e.AuthMethod == AuthMethodCLIHeld) {
		return fmt.Errorf("client enrollment %s harness_client %q with auth_method %q: %w",
			e.ID, e.HarnessClient, e.AuthMethod, ErrEnrollmentPairing)
	}
	if e.AuthMethod == AuthMethodCLIHeld && e.CredentialMode != CredentialSubscriptionContained {
		return fmt.Errorf("client enrollment %s auth_method %q with credential_mode %q: %w",
			e.ID, e.AuthMethod, e.CredentialMode, ErrEnrollmentPairing)
	}
	return nil
}

type EnrollmentGeneration struct {
	EnrollmentID        ClientEnrollmentID `json:"enrollment_id"`
	Ordinal             int                `json:"ordinal"`
	AuthStoreVolume     string             `json:"auth_store_volume"`
	StoreManifestDigest *Digest            `json:"store_manifest_digest"`
	LeaseFence          int64              `json:"lease_fence"`
	AccountBinding      string             `json:"account_binding"`
	TokenExpiry         *time.Time         `json:"token_expiry"`
	RecordedAt          time.Time          `json:"recorded_at"`
	ExecutionHostID     ExecutionHostID    `json:"execution_host_id,omitempty"`
}

func (g EnrollmentGeneration) Validate() error {
	if g.EnrollmentID == "" {
		return fmt.Errorf("enrollment generation enrollment_id: %w", ErrEmptyID)
	}
	if g.Ordinal < 0 {
		return fmt.Errorf("enrollment generation %s ordinal %d: %w", g.EnrollmentID, g.Ordinal, ErrNonPositive)
	}
	if g.AuthStoreVolume == "" {
		return fmt.Errorf("enrollment generation %s auth_store_volume: %w", g.EnrollmentID, ErrEmptyField)
	}
	if g.StoreManifestDigest != nil && !contentaddr.Valid(string(*g.StoreManifestDigest)) {
		return fmt.Errorf("enrollment generation %s store_manifest_digest %q: %w",
			g.EnrollmentID, *g.StoreManifestDigest, ErrInvalidDigest)
	}
	if g.LeaseFence < 1 {
		return fmt.Errorf("enrollment generation %s lease_fence %d: %w", g.EnrollmentID, g.LeaseFence, ErrNonPositive)
	}
	if g.AccountBinding == "" {
		return fmt.Errorf("enrollment generation %s account_binding: %w", g.EnrollmentID, ErrEmptyField)
	}
	if g.TokenExpiry != nil {
		if g.TokenExpiry.IsZero() {
			return fmt.Errorf("enrollment generation %s token_expiry: %w", g.EnrollmentID, ErrMissingTimestamp)
		}
		if g.TokenExpiry.Location() != time.UTC {
			return fmt.Errorf("enrollment generation %s token_expiry: %w", g.EnrollmentID, ErrTimestampNotUTC)
		}
	}
	if g.RecordedAt.IsZero() {
		return fmt.Errorf("enrollment generation %s recorded_at: %w", g.EnrollmentID, ErrMissingTimestamp)
	}
	if g.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("enrollment generation %s recorded_at: %w", g.EnrollmentID, ErrTimestampNotUTC)
	}
	return nil
}

func ValidateEnrollmentIdentityBinding(identity AuthIdentity, e ClientEnrollment) error {
	if e.AuthIdentityID != identity.ID {
		return fmt.Errorf("client enrollment %s names identity %s, bound to %s: %w",
			e.ID, e.AuthIdentityID, identity.ID, ErrParentKeyMismatch)
	}
	if identity.AccountBinding == "" {
		return fmt.Errorf("client enrollment %s under identity %s with no account binding: %w",
			e.ID, identity.ID, ErrAccountBindingMismatch)
	}
	if e.AccountBinding != identity.AccountBinding {
		return fmt.Errorf("client enrollment %s account %q, identity %s account %q: %w",
			e.ID, e.AccountBinding, identity.ID, identity.AccountBinding, ErrAccountBindingMismatch)
	}
	if (e.HarnessClient == HarnessClientAntigravityCLI) != (identity.Provider == AuthProviderGoogle) {
		return fmt.Errorf("client enrollment %s harness_client %q under identity %s provider %q: %w",
			e.ID, e.HarnessClient, identity.ID, identity.Provider, ErrEnrollmentPairing)
	}
	return nil
}

func ValidateEnrollmentGenerationBinding(e ClientEnrollment, g EnrollmentGeneration) error {
	if err := ValidateStoredEnrollmentGenerationBinding(e, g); err != nil {
		return err
	}
	if e.AuthMethod.SignsInPerHost() && g.ExecutionHostID == "" {
		return fmt.Errorf("enrollment generation %s ordinal %d under auth method %q names no execution host: %w",
			g.EnrollmentID, g.Ordinal, e.AuthMethod, ErrGenerationHostInconsistent)
	}
	return nil
}

func ValidateStoredEnrollmentGenerationBinding(e ClientEnrollment, g EnrollmentGeneration) error {
	if g.EnrollmentID != e.ID {
		return fmt.Errorf("enrollment generation names enrollment %s, bound to %s: %w",
			g.EnrollmentID, e.ID, ErrParentKeyMismatch)
	}
	if g.AccountBinding != e.AccountBinding {
		return fmt.Errorf("enrollment generation %s ordinal %d account %q, enrollment account %q: %w",
			g.EnrollmentID, g.Ordinal, g.AccountBinding, e.AccountBinding, ErrAccountBindingMismatch)
	}
	if e.AuthMethod.ExpiryObservable() {
		if g.TokenExpiry == nil {
			return fmt.Errorf("enrollment generation %s ordinal %d under auth method %q records no expiry: %w",
				g.EnrollmentID, g.Ordinal, e.AuthMethod, ErrGenerationExpiryInconsistent)
		}
	} else if g.TokenExpiry != nil {
		return fmt.Errorf("enrollment generation %s ordinal %d records an expiry auth method %q cannot observe: %w",
			g.EnrollmentID, g.Ordinal, e.AuthMethod, ErrGenerationExpiryInconsistent)
	}
	if e.AuthMethod.StoreDigested() {
		if g.StoreManifestDigest == nil {
			return fmt.Errorf("enrollment generation %s ordinal %d under auth method %q records no store manifest digest: %w",
				g.EnrollmentID, g.Ordinal, e.AuthMethod, ErrGenerationDigestInconsistent)
		}
	} else if g.StoreManifestDigest != nil {
		return fmt.Errorf("enrollment generation %s ordinal %d records a store manifest digest auth method %q never reads: %w",
			g.EnrollmentID, g.Ordinal, e.AuthMethod, ErrGenerationDigestInconsistent)
	}
	if !e.AuthMethod.SignsInPerHost() && g.ExecutionHostID != "" {
		return fmt.Errorf("enrollment generation %s ordinal %d names execution host %q, which auth method %q never binds: %w",
			g.EnrollmentID, g.Ordinal, g.ExecutionHostID, e.AuthMethod, ErrGenerationHostInconsistent)
	}
	return nil
}

func ValidateGenerationExpiryMargin(
	e ClientEnrollment, g EnrollmentGeneration, deadline time.Time, margin time.Duration,
) error {
	if err := ValidateEnrollmentGenerationBinding(e, g); err != nil {
		return err
	}
	if !e.AuthMethod.ExpiryObservable() {
		return nil
	}
	if deadline.IsZero() {
		return fmt.Errorf("enrollment generation %s ordinal %d attempt deadline: %w",
			g.EnrollmentID, g.Ordinal, ErrMissingTimestamp)
	}
	if margin < 0 {
		return fmt.Errorf("enrollment generation %s ordinal %d expiry margin %s: %w",
			g.EnrollmentID, g.Ordinal, margin, ErrNonPositive)
	}
	if g.TokenExpiry.Before(deadline.Add(margin)) {
		return fmt.Errorf("enrollment generation %s ordinal %d expires %s, attempt deadline %s with margin %s: %w",
			g.EnrollmentID, g.Ordinal, g.TokenExpiry.Format(time.RFC3339Nano),
			deadline.Format(time.RFC3339Nano), margin, ErrGenerationExpiryInsufficient)
	}
	return nil
}

type HarnessClientKind string

const (
	HarnessClientClaudeCode     HarnessClientKind = "claude_code"
	HarnessClientCodexCLI       HarnessClientKind = "codex_cli"
	HarnessClientAntigravityCLI HarnessClientKind = "antigravity_cli"
)

var AllHarnessClientKinds = []HarnessClientKind{
	HarnessClientClaudeCode, HarnessClientCodexCLI, HarnessClientAntigravityCLI,
}

func (k HarnessClientKind) valid() bool {
	switch k {
	case HarnessClientClaudeCode, HarnessClientCodexCLI, HarnessClientAntigravityCLI:
		return true
	default:
		return false
	}
}

type AuthMethod string

const (
	AuthMethodSetupToken AuthMethod = "setup_token"
	AuthMethodOAuth      AuthMethod = "oauth"
	AuthMethodCLIHeld    AuthMethod = "cli_held"
)

var AllAuthMethods = []AuthMethod{AuthMethodSetupToken, AuthMethodOAuth, AuthMethodCLIHeld}

func (m AuthMethod) valid() bool {
	switch m {
	case AuthMethodSetupToken, AuthMethodOAuth, AuthMethodCLIHeld:
		return true
	default:
		return false
	}
}

func (m AuthMethod) ExpiryObservable() bool {
	switch m {
	case AuthMethodSetupToken, AuthMethodCLIHeld:
		return false
	case AuthMethodOAuth:
		return true
	}
	return false
}

func (m AuthMethod) StoreDigested() bool {
	switch m {
	case AuthMethodSetupToken, AuthMethodOAuth:
		return true
	case AuthMethodCLIHeld:
		return false
	}
	return false
}

func (m AuthMethod) SignsInPerHost() bool {
	switch m {
	case AuthMethodSetupToken, AuthMethodOAuth:
		return false
	case AuthMethodCLIHeld:
		return true
	}
	return false
}
