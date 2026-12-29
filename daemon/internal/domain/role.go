package domain

import (
	"fmt"
	"slices"
)

func (r RoleName) LaunchShape() LaunchShape {
	switch r {
	case RoleSpecifier, RoleImplementer, RoleRemediator, RoleReviewer, RoleShadowReviewer:
		return LaunchShapeWard
	case RoleDiagnostic, RoleTaskNamer, RolePublicationAuthor, RoleFindingClassifier,
		RoleFindingAdjudicator, RoleDriftAuditor, RoleAttentionDiscussion, RoleBriefer, RoleTriager, RoleAutomationAdvisor:
		return LaunchShapeWardless
	}
	return ""
}

func (r RoleName) Stage() (StageName, bool) {
	switch r {
	case RoleSpecifier:
		return StageNameSpecification, true
	case RoleImplementer, RoleRemediator:
		return StageNameImplementation, true
	case RoleReviewer, RoleShadowReviewer:
		return StageNameReview, true
	case RoleDiagnostic, RoleTaskNamer, RolePublicationAuthor, RoleFindingClassifier,
		RoleFindingAdjudicator, RoleDriftAuditor, RoleAttentionDiscussion, RoleBriefer, RoleTriager, RoleAutomationAdvisor:
		return "", false
	}
	return "", false
}

func (r RoleName) Sites() []string {
	switch r {
	case RoleDiagnostic:
		return []string{"execution_diagnostic"}
	case RoleTaskNamer:
		return []string{"task_namer"}
	case RolePublicationAuthor:
		return []string{"publication_author_explain", "publication_author_propose"}
	case RoleFindingClassifier:
		return []string{"finding_classifier"}
	case RoleFindingAdjudicator:
		return []string{"finding_adjudicator", "duplicate_search", "follow_up_filing_author"}
	case RoleAttentionDiscussion:
		return []string{"attention_discussion"}
	case RoleDriftAuditor:
		return []string{"drift_auditor"}
	case RoleAutomationAdvisor:
		return []string{"automation_integration", "automation_cleanup"}
	case RoleTriager:
		return []string{"specifier_triage"}
	case RoleBriefer:
		return nil
	case RoleSpecifier, RoleImplementer, RoleRemediator, RoleReviewer, RoleShadowReviewer:
		return nil
	}
	return nil
}

func RoleForSite(site string) (RoleName, bool) {
	for _, role := range AllAgentRoles {
		if slices.Contains(role.Sites(), site) {
			return role, true
		}
	}
	return "", false
}

var WritingRoles = []RoleName{RoleImplementer, RoleRemediator}

func (r RoleName) JudgesWrittenWork() bool {
	switch r {
	case RoleReviewer, RoleFindingAdjudicator, RoleDriftAuditor:
		return true
	case RoleSpecifier, RoleImplementer, RoleRemediator, RoleShadowReviewer,
		RoleDiagnostic, RoleTaskNamer, RolePublicationAuthor, RoleFindingClassifier,
		RoleAttentionDiscussion, RoleBriefer, RoleTriager, RoleAutomationAdvisor:
		return false
	}
	return false
}

type LineageRelation string

const (
	LineageMatched  LineageRelation = "matched"
	LineageDiffered LineageRelation = "differed"
	LineageUnknown  LineageRelation = "unknown"
)

var AllLineageRelations = []LineageRelation{LineageMatched, LineageDiffered, LineageUnknown}

func (r LineageRelation) valid() bool {
	switch r {
	case LineageMatched, LineageDiffered, LineageUnknown:
		return true
	default:
		return false
	}
}

func (r LineageRelation) Validate() error {
	if !r.valid() {
		return fmt.Errorf("lineage relation %q: %w", r, ErrInvalidLineageRelation)
	}
	return nil
}

func CompareLineage(judging, writing string) LineageRelation {
	switch {
	case judging == "" || writing == "":
		return LineageUnknown
	case judging == writing:
		return LineageMatched
	default:
		return LineageDiffered
	}
}
