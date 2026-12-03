package importer

import (
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

// DefaultAutomationControlPatterns is the §5.5 automation-control path
// class: paths CI or an agent runtime executes with implicit
// GITHUB_TOKEN and OIDC authority even when no secret is named in YAML,
// plus the fixed configuration paths of common non-GitHub CI systems
// ("CI entrypoints") and executable agent-hook locations. These are a
// mandatory minimum, never disableable; matching is case-insensitive
// because a downstream checkout may be.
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

// DefaultReviewerInstructionPatterns is the §5.8 reviewer-instruction
// path class: AGENTS.md at any depth, AGENTS.override.md, .codex/**,
// and peers — the vendor instruction, agent-definition, and skill
// surfaces automated reviewers and coding agents auto-load. It includes
// Antigravity's four workspace roots, .agents/, .agent/, _agents/, and
// _agent/, whole: the plan lists rules, skills, agents, plugins, MCP
// servers, and hooks among what the CLI loads from them, the spike saw
// their hooks and MCP servers run, and settings and registries sit
// there too, so a new file name in a root is covered without a change
// here. The roots are matched at the repository root only, like
// .gemini/**, because the CLI loads them from the working directory and
// its ancestors (a nested root was untested); the directories a
// registry names aren't followed.
//
// Detection is a mandatory minimum, never disableable; a match lifts as
// an advisory finding (revision 42) because no launch runs a
// candidate's copy of these files: Claude and Codex launches compose
// them from the trusted base, and the plan requires an Antigravity
// launch's working tree to carry none of them (docs/plan.md,
// Antigravity: A Sign-In the CLI Holds; the review provider's removal
// is #3952). Antigravity runs workspace hooks, so detection alone would
// not contain them; the finding surfaces the change for a reader.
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

// DefaultGitMetadataPatterns flags git metadata that steers downstream
// checkout, diff, filter, or submodule behaviour when the imported
// commit is later materialized. .gitignore and .mailmap stay plain
// content: they influence neither execution nor trust.
var DefaultGitMetadataPatterns = []string{
	"**/.gitmodules",
	"**/.gitattributes",
}

// Pattern accessors: the plan's classes are mandatory minimums, so the
// defaults ALWAYS apply and any caller-supplied patterns are ADDED, not
// substituted. A caller can widen a gate but can never narrow or
// disable it (an empty or partial override cannot drop a default, the
// safety failure §12 guards against).
func (p Policy) automationControl() []string {
	return append(append([]string{}, DefaultAutomationControlPatterns...), p.ExtraAutomationControlPatterns...)
}

func (p Policy) reviewerInstruction() []string {
	return append(append([]string{}, DefaultReviewerInstructionPatterns...), p.ExtraReviewerInstructionPatterns...)
}

func (p Policy) gitMetadata() []string {
	return append(append([]string{}, DefaultGitMetadataPatterns...), p.ExtraGitMetadataPatterns...)
}

// The remaining §5.8 control-plane categories (verification recipes, prompts
// and policy, egress and trust profiles, materiality rules) have no universal
// mandatory-minimum defaults: their trusted files live at repository-specific
// locations, so the whole class is loaded from the repository's trust profile
// (see WithProtectedPaths) rather than a hard-coded list. The accessors return
// only the caller-supplied extras; the widen-only rule holds trivially because
// the default is empty. A repository that supplies no widening for one of
// these categories gets no import-stage coverage of it — the fail-closed
// requirement lives in WithProtectedPaths, which refuses to build a policy
// from an absent or invalid profile.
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

// controlPlaneClasses is the complete §5.8 control-plane path class: one row
// per domain.ControlPlaneCategory, pairing the importer FindingKind emitted
// for a match with the domain category it lifts to and the widen-only pattern
// accessor that defines it. It is the single source applyPolicy emits from and
// categoryFor (the Finding.Candidate lift) resolves categories from, so the
// gate and the lift can never disagree on a category. TestControlPlaneCategory‐
// Coverage asserts every domain.AllControlPlaneCategories member appears here
// exactly once — the runtime completeness check the exhaustive linter, which
// sees no enum in a table literal, cannot give.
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

// categoryFor returns the §5.8 category a control-plane FindingKind lifts to.
// The second result is false for a non-control-plane kind, so a caller that
// mis-routes a repo-change or integrity kind here does not silently mint a
// zero category.
func categoryFor(kind FindingKind) (domain.ControlPlaneCategory, bool) {
	for _, cl := range controlPlaneClasses {
		if cl.kind == kind {
			return cl.category, true
		}
	}
	return "", false
}

// PublishBlockingPatterns lists, sorted and without duplicates, every path
// pattern whose match is fatal under the publish_strict finding profile and
// the policy's automation-change stance: each control-plane class whose
// finding is not advisory, plus git metadata, with
// the defaults and the policy's widening together. It reads the same Fatal
// predicate the pipeline applies to an import's findings, so the list and the
// gate cannot disagree on a class. The list informs a writer before it edits;
// it grants nothing, and import still derives its own patterns from the trust
// profile.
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

// applyPolicy evaluates the path-class, allowlist, and size policy over
// the derived change set, deletions included: removing a workflow or an
// AGENTS.md changes what CI runs and what reviewers obey exactly as
// adding one does. Class findings are publish-blocking routes, not
// import failures, so the commit still exists for the §5.5
// control-plane path.
func applyPolicy(changes []plannedChange, pol Policy) []Finding {
	var findings []Finding
	var contentBytes int64
	for _, c := range changes {
		// The mandatory classes match against the alias-normalized path
		// (trailing dot/space and NTFS ADS suffix trimmed,
		// HFS-ignorable stripped): a
		// canonical candidate path can still materialize as a protected
		// name on a downstream NTFS/HFS checkout, and the finding must
		// fire on the name that will exist there. The finding still
		// reports the actual candidate path.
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
		// Size policy bounds content the candidate introduced. A deletion
		// introduces none, and a fromBase change is mode-only over bytes
		// already in the trusted base, so neither is size-accounted: a
		// chmod on a large tracked file must not trip a size_violation.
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

// matchAny reports whether p matches any of the slash-separated glob
// patterns, where "**" spans any number of path segments and other
// segments use path.Match semantics. foldCase applies the same NFC +
// Unicode full case fold as the APFS collision model; simple lowercasing
// misses aliases such as the ﬁ ligature → fi. The allowlist matches
// exactly, since it names this repository's declared paths.
func matchAny(patterns []string, p string, foldCase bool) bool {
	return pathfold.MatchAny(patterns, p, foldCase)
}

// MatchesAllowlist applies the same case-sensitive path policy as import.
func MatchesAllowlist(patterns []string, p string) bool {
	return matchAny(patterns, p, false)
}
