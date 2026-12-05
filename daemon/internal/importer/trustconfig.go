package importer

import (
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (p Policy) WithProtectedPaths(profile domain.AutomationTrustProfile) (Policy, error) {
	if err := profile.Validate(); err != nil {
		return Policy{}, fmt.Errorf("protected paths from trust profile: %w: %w", err, ErrInvalidOptions)
	}
	cfg := profile.ProtectedPaths
	p.CommitPlan = profile.CommitPlan
	p.MessageRuleset = profile.MessageRuleset
	p.CandidateAutomationChanges = ""
	if profile.CandidateAutomationChanges != domain.AutomationChangesBlocked {
		p.CandidateAutomationChanges = profile.CandidateAutomationChanges
	}
	p.ExtraAutomationControlPatterns = slices.Clone(cfg.ExtraAutomationControlPatterns)
	p.ExtraReviewerInstructionPatterns = slices.Clone(cfg.ExtraReviewerInstructionPatterns)
	p.ExtraGitMetadataPatterns = slices.Clone(cfg.ExtraGitMetadataPatterns)
	p.ExtraVerificationRecipePatterns = slices.Clone(cfg.ExtraVerificationControlPatterns)
	p.ExtraPromptsPolicyPatterns = slices.Clone(cfg.ExtraPromptsAndPolicyPatterns)
	p.ExtraEgressTrustPatterns = slices.Clone(cfg.ExtraEgressAndTrustPatterns)
	p.ExtraMaterialityRulesPatterns = slices.Clone(cfg.ExtraMaterialityRulesPatterns)
	return p, nil
}
