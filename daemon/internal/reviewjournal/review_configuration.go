package reviewjournal

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type ReviewConfiguration struct {
	WorkspaceTarget             string
	ProviderEndpoints           []string
	ApprovedImage               string
	ObserverImage               string
	Model                       string
	ReasoningEffort             string
	AccessTokenLifetimeFloor    time.Duration
	AccessTokenRefreshThreshold time.Duration
}

func (c ReviewConfiguration) refreshThreshold() time.Duration {
	return runnerio.CodexAuthRefreshThreshold(c.AccessTokenLifetimeFloor, c.AccessTokenRefreshThreshold)
}

type RoutedReview interface {
	ReviewReading
	ConfigurationVersion() string
	PromptProtocol() string
	ReviewCommand(workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA string) []string
	RequiresExpiringCredential() bool
	AcceptsAuthMode(mode runnerio.CodexAuthMode) bool
}

type CodexRoutedReview struct {
	CodexReviewReading
}

var _ RoutedReview = CodexRoutedReview{}

func (CodexRoutedReview) ConfigurationVersion() string { return "codex-review-configuration-v4" }

func (CodexRoutedReview) PromptProtocol() string { return CodexProductionReviewPromptVersion }

func (CodexRoutedReview) ReviewCommand(
	workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA string,
) []string {
	return CodexReviewCommand(workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA)
}

func (CodexRoutedReview) RequiresExpiringCredential() bool { return true }

func (CodexRoutedReview) AcceptsAuthMode(mode runnerio.CodexAuthMode) bool {
	return mode == runnerio.CodexAuthSubscription || mode == runnerio.CodexAuthAPIKey
}

type ClaudeRoutedReview struct {
	ClaudeReviewReading
}

var _ RoutedReview = ClaudeRoutedReview{}

func (ClaudeRoutedReview) ConfigurationVersion() string { return "claude-review-configuration-v1" }

func (ClaudeRoutedReview) PromptProtocol() string { return "claude-production-review-prompt-v4" }

func (ClaudeRoutedReview) ReviewCommand(
	workspaceTarget, model, reasoningEffort, prompt, _, _ string,
) []string {
	return ClaudeReviewCommand(workspaceTarget, model, reasoningEffort, prompt)
}

func (ClaudeRoutedReview) RequiresExpiringCredential() bool { return false }

func (ClaudeRoutedReview) AcceptsAuthMode(mode runnerio.CodexAuthMode) bool {
	return mode == runnerio.CodexAuthSetupToken
}

type codexReviewConfigurationEnvelope struct {
	Version                     string                 `json:"version"`
	Topology                    string                 `json:"topology"`
	ApprovedImage               string                 `json:"approved_image"`
	ObserverImage               string                 `json:"observer_image"`
	WorkspaceTarget             string                 `json:"workspace_target"`
	WorkspaceSizeMB             int64                  `json:"workspace_size_mb"`
	ProviderEndpoints           []string               `json:"provider_endpoints"`
	Model                       string                 `json:"model"`
	ReasoningEffort             string                 `json:"reasoning_effort"`
	AccessTokenLifetimeFloor    int64                  `json:"access_token_lifetime_floor_ns"`
	AccessTokenRefreshThreshold int64                  `json:"access_token_refresh_threshold_ns"`
	AuthMode                    runnerio.CodexAuthMode `json:"auth_mode"`
	AuthIdentityID              domain.AuthIdentityID  `json:"auth_identity_id"`
	CostOwner                   string                 `json:"cost_owner"`
	CommandTemplateDigest       string                 `json:"command_template_digest"`
	PromptProtocol              string                 `json:"prompt_protocol"`
}

func newCodexReviewConfigurationEnvelope(
	provider RoutedReview,
	cfg ReviewConfiguration,
	workspaceSizeMB int64,
	authMode runnerio.CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (codexReviewConfigurationEnvelope, error) {
	if cfg.WorkspaceTarget == "" || !runnerio.DigestPinnedImagePattern.MatchString(cfg.ApprovedImage) ||
		!runnerio.DigestPinnedImagePattern.MatchString(cfg.ObserverImage) || cfg.Model == "" ||
		cfg.ReasoningEffort == "" || len(cfg.ProviderEndpoints) == 0 ||
		workspaceSizeMB <= 0 || !authMode.Valid() || !provider.AcceptsAuthMode(authMode) ||
		authIdentityID == "" || costOwner == "" {
		return codexReviewConfigurationEnvelope{}, runnerio.ErrInvalidCodexReviewSpec
	}
	if provider.RequiresExpiringCredential() &&
		(cfg.AccessTokenLifetimeFloor <= 0 || cfg.refreshThreshold() <= cfg.AccessTokenLifetimeFloor) {
		return codexReviewConfigurationEnvelope{}, runnerio.ErrInvalidCodexReviewSpec
	}
	endpoints := slices.Clone(cfg.ProviderEndpoints)
	slices.Sort(endpoints)
	template := provider.ReviewCommand(
		cfg.WorkspaceTarget, cfg.Model, cfg.ReasoningEffort, "<runtime-review-prompt>",
		"<bound-base-sha>", "<bound-head-sha>")
	return codexReviewConfigurationEnvelope{
		Version: provider.ConfigurationVersion(), Topology: provider.TopologyVersion(),
		ApprovedImage: cfg.ApprovedImage, ObserverImage: cfg.ObserverImage,
		WorkspaceTarget: cfg.WorkspaceTarget, WorkspaceSizeMB: workspaceSizeMB,
		ProviderEndpoints: endpoints, Model: cfg.Model, ReasoningEffort: cfg.ReasoningEffort,
		AccessTokenLifetimeFloor:    int64(cfg.AccessTokenLifetimeFloor),
		AccessTokenRefreshThreshold: int64(cfg.refreshThreshold()), AuthMode: authMode,
		AuthIdentityID: authIdentityID, CostOwner: costOwner,
		CommandTemplateDigest: digestStrings(template),
		PromptProtocol:        provider.PromptProtocol(),
	}, nil
}

func digestCodexReviewConfigurationEnvelope(
	envelope codexReviewConfigurationEnvelope,
) (domain.Digest, error) {
	body, err := json.Marshal(envelope)
	if err != nil {
		return "", err
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

func CodexReviewConfigurationDigest(
	cfg ReviewConfiguration,
	workspaceSizeMB int64,
	authMode runnerio.CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	return ReviewConfigurationDigest(
		CodexRoutedReview{}, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner,
	)
}

func ClaudeReviewConfigurationDigest(
	cfg ReviewConfiguration,
	workspaceSizeMB int64,
	authMode runnerio.CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	return ReviewConfigurationDigest(
		ClaudeRoutedReview{}, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner,
	)
}

func ReviewConfigurationDigest(
	provider RoutedReview,
	cfg ReviewConfiguration,
	workspaceSizeMB int64,
	authMode runnerio.CodexAuthMode,
	authIdentityID domain.AuthIdentityID,
	costOwner string,
) (domain.Digest, error) {
	envelope, err := newCodexReviewConfigurationEnvelope(
		provider, cfg, workspaceSizeMB, authMode, authIdentityID, costOwner,
	)
	if err != nil {
		return "", err
	}
	return digestCodexReviewConfigurationEnvelope(envelope)
}

func digestStrings(values []string) string {
	h := sha256.New()
	for _, value := range values {
		h.Write([]byte(value))
		h.Write([]byte{0})
	}
	return contentaddr.Format(h.Sum(nil))
}
