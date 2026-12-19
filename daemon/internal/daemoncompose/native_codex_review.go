package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const codexReviewConfigurationVersion = "codex-cordoned-review-configuration-v1"

func NativeCodexReviewer(cfg ClaudeDriverConfig) bool {
	return cfg.ReviewAuthMode == runnerio.CodexAuthSubscription &&
		cfg.ReviewInputRoot != "" && cfg.Cordon.CodexCLI != "" && cfg.Cordon.CodexCLISHA256 != ""
}

type codexReviewConfiguration struct {
	Version        string                 `json:"version"`
	Topology       string                 `json:"topology"`
	CLISHA256      string                 `json:"cli_sha256"`
	Launch         domain.Digest          `json:"launch"`
	PromptProtocol string                 `json:"prompt_protocol"`
	Model          string                 `json:"model"`
	NativeEffort   string                 `json:"native_effort"`
	AuthMode       runnerio.CodexAuthMode `json:"auth_mode"`
	AuthIdentityID domain.AuthIdentityID  `json:"auth_identity_id"`
	CostOwner      string                 `json:"cost_owner"`
}

func codexReviewConfigurationDigest(cfg ClaudeDriverConfig) (domain.Digest, error) {
	if !NativeCodexReviewer(cfg) || cfg.ReviewAuthIdentityID == "" || cfg.ReviewCostOwner == "" {
		return "", errors.New("the cordoned Codex review configuration needs a subscription, a pinned CLI, an identity, and a cost owner")
	}
	args, err := codex.CordonReviewArgs(cfg.ReviewModel, cfg.ReviewReasoningEffort, "/checkout", "/schema")
	if err != nil {
		return "", fmt.Errorf("digest the cordoned Codex review configuration: %w", err)
	}
	body, err := json.Marshal(codexReviewConfiguration{
		Version: codexReviewConfigurationVersion, Topology: reviewjournal.CodexReviewTopologyVersion,
		CLISHA256: cfg.Cordon.CodexCLISHA256, Launch: cordon.CodexReviewLaunchDigest(args),
		PromptProtocol: reviewjournal.CodexProductionReviewPromptVersion,
		Model:          cfg.ReviewModel, NativeEffort: cfg.ReviewReasoningEffort,
		AuthMode: cfg.ReviewAuthMode, AuthIdentityID: cfg.ReviewAuthIdentityID, CostOwner: cfg.ReviewCostOwner,
	})
	if err != nil {
		return "", fmt.Errorf("digest the cordoned Codex review configuration: %w", err)
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

func StoredCodexPinApproval(
	st *store.Store, enabled []domain.ProjectID, launch RunLaunch, now func() time.Time,
) func(context.Context, domain.CordonPin) error {
	return func(ctx context.Context, pin domain.CordonPin) error {
		projects, _, err := loadEnabledProjects(ctx, st, enabled)
		if err != nil {
			return err
		}
		if len(projects) == 0 {
			return errors.New("no enabled project's settings load, so the review configuration can't be checked")
		}
		cfg := storedRunConfig(projects, launch)
		cfg.Cordon.CodexCLI, cfg.Cordon.CodexCLISHA256 = pin.Path, pin.SHA256
		if !NativeCodexReviewer(cfg) {
			return nil
		}
		agents, err := LoadAgentSelection(ctx, cfg)
		if err != nil {
			return err
		}
		if cfg, err = ResolveReviewSelection(ctx, st, agents.Tree, cfg, now().UTC()); err != nil {
			return err
		}
		_, err = requireApprovedReviewConfiguration(ctx, st, cfg)
		return err
	}
}
