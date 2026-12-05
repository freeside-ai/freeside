package importer

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type FindingKind string

const (
	FindingNonRegularChange        FindingKind = "non_regular_change"
	FindingInvalidPathEntry        FindingKind = "invalid_path_entry"
	FindingBlobOmitted             FindingKind = "blob_omitted"
	FindingAutomationControlPath   FindingKind = "automation_control_path"
	FindingReviewerInstructionPath FindingKind = "reviewer_instruction_path"
	FindingGitMetadataPath         FindingKind = "git_metadata_path"
	FindingVerificationRecipePath  FindingKind = "verification_recipe_path"
	FindingPromptsPolicyPath       FindingKind = "prompts_policy_path"
	FindingEgressTrustPath         FindingKind = "egress_trust_path"
	FindingMaterialityRulesPath    FindingKind = "materiality_rules_path"
	FindingAllowlistViolation      FindingKind = "allowlist_violation"
	FindingSizeViolation           FindingKind = "size_violation"
	FindingPathCollision           FindingKind = "path_collision"
	FindingSecret                  FindingKind = "secret"
	FindingSecretScanSkipped       FindingKind = "secret_scan_skipped"
	FindingCommitPlanSecret        FindingKind = "commit_plan_secret" //nolint:gosec // Finding name, not a credential.
)

var AllFindingKinds = []FindingKind{
	FindingNonRegularChange,
	FindingInvalidPathEntry,
	FindingBlobOmitted,
	FindingAutomationControlPath,
	FindingReviewerInstructionPath,
	FindingGitMetadataPath,
	FindingVerificationRecipePath,
	FindingPromptsPolicyPath,
	FindingEgressTrustPath,
	FindingMaterialityRulesPath,
	FindingAllowlistViolation,
	FindingSizeViolation,
	FindingPathCollision,
	FindingSecret,
	FindingSecretScanSkipped,
	FindingCommitPlanSecret,
}

func (k FindingKind) valid() bool {
	switch k {
	case FindingNonRegularChange, FindingInvalidPathEntry,
		FindingBlobOmitted, FindingAutomationControlPath,
		FindingReviewerInstructionPath, FindingGitMetadataPath,
		FindingVerificationRecipePath, FindingPromptsPolicyPath,
		FindingEgressTrustPath, FindingMaterialityRulesPath,
		FindingAllowlistViolation, FindingSizeViolation,
		FindingPathCollision, FindingSecret, FindingSecretScanSkipped,
		FindingCommitPlanSecret:
		return true
	default:
		return false
	}
}

func (k FindingKind) blocksCommit() bool {
	switch k {
	case FindingNonRegularChange, FindingInvalidPathEntry, FindingBlobOmitted,
		FindingCommitPlanSecret:
		return true
	case FindingAutomationControlPath, FindingReviewerInstructionPath,
		FindingGitMetadataPath, FindingVerificationRecipePath,
		FindingPromptsPolicyPath, FindingEgressTrustPath,
		FindingMaterialityRulesPath, FindingAllowlistViolation,
		FindingSizeViolation, FindingPathCollision, FindingSecret,
		FindingSecretScanSkipped:
		return false
	}
	return false
}

func (k FindingKind) inapplicableToExcludedAddition() bool {
	switch k {
	case FindingAllowlistViolation, FindingBlobOmitted, FindingNonRegularChange,
		FindingSizeViolation, FindingSecretScanSkipped:
		return true
	case FindingInvalidPathEntry, FindingCommitPlanSecret, FindingSecret,
		FindingAutomationControlPath, FindingReviewerInstructionPath,
		FindingGitMetadataPath, FindingVerificationRecipePath,
		FindingPromptsPolicyPath, FindingEgressTrustPath,
		FindingMaterialityRulesPath, FindingPathCollision:
		return false
	}
	return false
}

type FindingProfile string

const (
	FindingProfilePublishStrict FindingProfile = "publish_strict"
	FindingProfileSpecification FindingProfile = "specification"
)

var AllFindingProfiles = []FindingProfile{
	FindingProfilePublishStrict,
	FindingProfileSpecification,
}

func (p FindingProfile) valid() bool {
	switch p {
	case FindingProfilePublishStrict, FindingProfileSpecification:
		return true
	default:
		return false
	}
}

func (f Finding) Fatal(profile *FindingProfile, stance domain.AutomationChangePolicy) bool {
	return f.Kind.fatalForProfile(profile, stance)
}

func (f Finding) Advisory(stance domain.AutomationChangePolicy) bool {
	return f.Kind.advisory(stance)
}

func AllAdvisory(findings []Finding, stance domain.AutomationChangePolicy) bool {
	for _, f := range findings {
		if !f.Advisory(stance) {
			return false
		}
	}
	return true
}

func (k FindingKind) advisory(stance domain.AutomationChangePolicy) bool {
	cat, ok := categoryFor(k)
	return ok && cat.AdvisoryUnder(stance)
}

func (k FindingKind) fatalForProfile(profile *FindingProfile, stance domain.AutomationChangePolicy) bool {
	if profile == nil {
		return !k.advisory(stance)
	}
	switch *profile {
	case FindingProfilePublishStrict:
		return !k.advisory(stance)
	case FindingProfileSpecification:
		return k.fatalForSpecification()
	}
	return true
}

func (k FindingKind) fatalForSpecification() bool {
	switch k {
	case FindingNonRegularChange, FindingInvalidPathEntry, FindingBlobOmitted,
		FindingCommitPlanSecret:
		return true
	case FindingSecret, FindingAutomationControlPath,
		FindingReviewerInstructionPath, FindingVerificationRecipePath,
		FindingPromptsPolicyPath, FindingEgressTrustPath,
		FindingMaterialityRulesPath, FindingGitMetadataPath:
		return true
	case FindingAllowlistViolation, FindingSizeViolation,
		FindingPathCollision, FindingSecretScanSkipped:
		return false
	}
	return true
}

type Finding struct {
	Path    string      `json:"path,omitempty"`
	PathHex string      `json:"path_hex,omitempty"`
	Kind    FindingKind `json:"kind"`
	Rule    string      `json:"rule,omitempty"`
	Line    int         `json:"line,omitempty"`
	Detail  string      `json:"detail,omitempty"`
}

func (f Finding) Candidate(stance domain.AutomationChangePolicy) domain.CandidateFinding {
	detail := f.Detail
	if f.Rule != "" || f.Line != 0 {
		loc := fmt.Sprintf("rule=%s line=%d", f.Rule, f.Line)
		if detail == "" {
			detail = loc
		} else {
			detail = detail + "; " + loc
		}
	}
	cf := domain.CandidateFinding{
		Kind:        string(f.Kind),
		Origin:      domain.FindingOriginImport,
		Path:        f.Path,
		PathHex:     f.PathHex,
		Detail:      detail,
		Disposition: domain.DispositionBlocking,
	}
	switch f.Kind {
	case FindingNonRegularChange, FindingInvalidPathEntry, FindingBlobOmitted:
		cf.Class = domain.FindingClassImportIntegrity
	case FindingAllowlistViolation, FindingSizeViolation,
		FindingPathCollision, FindingGitMetadataPath:
		cf.Class = domain.FindingClassRepoChangePolicy
	case FindingSecret, FindingSecretScanSkipped, FindingCommitPlanSecret:
		cf.Class = domain.FindingClassSecret
	case FindingAutomationControlPath, FindingReviewerInstructionPath,
		FindingVerificationRecipePath, FindingPromptsPolicyPath,
		FindingEgressTrustPath, FindingMaterialityRulesPath:
		cat, _ := categoryFor(f.Kind)
		cf.Class = domain.FindingClassControlPlane
		cf.Category = &cat
		if f.Kind.advisory(stance) {
			cf.Disposition = domain.DispositionAdvisory
		}
	}
	return cf
}
