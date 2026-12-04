package importer

import (
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

var DefaultAutomationControlPatterns = []string{
	".github/workflows/**",
	".github/actions/**",
	".github/dependabot.yml",
	".github/hooks/**",
	"**/action.yml",
	"**/action.yaml",
	".gitlab-ci.yml",
	"Jenkinsfile",
	".circleci/**",
	"azure-pipelines.yml",
	".travis.yml",
}

var DefaultReviewerInstructionPatterns = []string{
	"**/AGENTS.md",
	"**/AGENTS.override.md",
	".codex/**",
	"**/CLAUDE.md",
	"**/CLAUDE.local.md",
	".claude/**",
	"**/GEMINI.md",
	".gemini/**",
	".cursor/**",
	".cursorrules",
	".windsurfrules",
	".windsurf/rules/**",
	".github/copilot-instructions.md",
	".github/instructions/**",
	".github/agents/**",
	".github/skills/**",
	".agents/**",
	".agent/**",
	"_agents/**",
	"_agent/**",
}

var DefaultGitMetadataPatterns = []string{
	"**/.gitmodules",
	"**/.gitattributes",
}

func (p Policy) automationControl() []string {
	return append(append([]string{}, DefaultAutomationControlPatterns...), p.ExtraAutomationControlPatterns...)
}

func (p Policy) reviewerInstruction() []string {
	return append(append([]string{}, DefaultReviewerInstructionPatterns...), p.ExtraReviewerInstructionPatterns...)
}

func (p Policy) gitMetadata() []string {
	return append(append([]string{}, DefaultGitMetadataPatterns...), p.ExtraGitMetadataPatterns...)
}

func (p Policy) verificationRecipe() []string {
	return append([]string{}, p.ExtraVerificationRecipePatterns...)
}

func (p Policy) promptsPolicy() []string {
	return append([]string{}, p.ExtraPromptsPolicyPatterns...)
}

func (p Policy) egressTrust() []string {
	return append([]string{}, p.ExtraEgressTrustPatterns...)
}

func (p Policy) materialityRules() []string {
	return append([]string{}, p.ExtraMaterialityRulesPatterns...)
}

var controlPlaneClasses = []struct {
	kind     FindingKind
	category domain.ControlPlaneCategory
	patterns func(Policy) []string
}{
	{FindingAutomationControlPath, domain.ControlPlaneWorkflowConfiguration, Policy.automationControl},
	{FindingReviewerInstructionPath, domain.ControlPlaneReviewerInstructions, Policy.reviewerInstruction},
	{FindingVerificationRecipePath, domain.ControlPlaneVerificationRecipes, Policy.verificationRecipe},
	{FindingPromptsPolicyPath, domain.ControlPlanePromptsAndPolicy, Policy.promptsPolicy},
	{FindingEgressTrustPath, domain.ControlPlaneEgressAndTrust, Policy.egressTrust},
	{FindingMaterialityRulesPath, domain.ControlPlaneMaterialityRules, Policy.materialityRules},
}

func categoryFor(kind FindingKind) (domain.ControlPlaneCategory, bool) {
	for _, cl := range controlPlaneClasses {
		if cl.kind == kind {
			return cl.category, true
		}
	}
	return "", false
}

func (p Policy) PublishBlockingPatterns() []string {
	var patterns []string
	for _, cl := range controlPlaneClasses {
		if (Finding{Kind: cl.kind}).Fatal(nil, p.CandidateAutomationChanges) {
			patterns = append(patterns, cl.patterns(p)...)
		}
	}
	if (Finding{Kind: FindingGitMetadataPath}).Fatal(nil, p.CandidateAutomationChanges) {
		patterns = append(patterns, p.gitMetadata()...)
	}
	slices.Sort(patterns)
	return slices.Compact(patterns)
}

func applyPolicy(changes []plannedChange, pol Policy) []Finding {
	var findings []Finding
	var contentBytes int64
	for _, c := range changes {
		classPath := pathfold.NormalizeAliases(c.path)
		for _, cl := range controlPlaneClasses {
			if matchAny(cl.patterns(pol), classPath, true) {
				findings = append(findings, c.finding(cl.kind, string(c.kind)))
			}
		}
		if matchAny(pol.gitMetadata(), classPath, true) {
			findings = append(findings, c.finding(FindingGitMetadataPath, string(c.kind)))
		}
		if pol.Allowlist != nil && !matchAny(pol.Allowlist, c.path, false) {
			findings = append(findings, c.finding(FindingAllowlistViolation, string(c.kind)))
		}
		if c.kind == ChangeDeleted || c.fromBase {
			continue
		}
		if pol.MaxBlobBytes > 0 && c.size > pol.MaxBlobBytes {
			findings = append(findings, Finding{Path: c.path, Kind: FindingSizeViolation, Detail: fmt.Sprintf("%d bytes exceed the per-file cap of %d", c.size, pol.MaxBlobBytes)})
		}
		contentBytes += c.size
	}
	if pol.MaxTotalBytes > 0 && contentBytes > pol.MaxTotalBytes {
		findings = append(findings, Finding{Kind: FindingSizeViolation, Detail: fmt.Sprintf("change set carries %d content bytes, cap %d", contentBytes, pol.MaxTotalBytes)})
	}
	return findings
}

func matchAny(patterns []string, p string, foldCase bool) bool {
	return pathfold.MatchAny(patterns, p, foldCase)
}

func MatchesAllowlist(patterns []string, p string) bool {
	return matchAny(patterns, p, false)
}
