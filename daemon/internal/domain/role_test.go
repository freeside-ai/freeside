package domain_test

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRoleShapeAndPlace(t *testing.T) {
	t.Parallel()
	wardStages := map[domain.RoleName]domain.StageName{
		domain.RoleSpecifier:      domain.StageNameSpecification,
		domain.RoleImplementer:    domain.StageNameImplementation,
		domain.RoleRemediator:     domain.StageNameImplementation,
		domain.RoleReviewer:       domain.StageNameReview,
		domain.RoleShadowReviewer: domain.StageNameReview,
	}
	owners := map[string]domain.RoleName{}
	for _, role := range domain.AllAgentRoles {
		stage, inStage := role.Stage()
		wantStage, ward := wardStages[role]
		if ward {
			if role.LaunchShape() != domain.LaunchShapeWard || !inStage || stage != wantStage {
				t.Fatalf("%s: shape %q, stage %q (%t), want ward in %q", role, role.LaunchShape(), stage, inStage, wantStage)
			}
			if len(role.Sites()) != 0 {
				t.Fatalf("ward role %s names sites %v", role, role.Sites())
			}
			continue
		}
		if role.LaunchShape() != domain.LaunchShapeWardless || inStage {
			t.Fatalf("%s: shape %q, stage %q (%t), want wardless with no stage", role, role.LaunchShape(), stage, inStage)
		}
		for _, site := range role.Sites() {
			if prior, taken := owners[site]; taken {
				t.Fatalf("site %q belongs to both %s and %s", site, prior, role)
			}
			owners[site] = role
			if got, ok := domain.RoleForSite(site); !ok || got != role {
				t.Fatalf("RoleForSite(%q) = %q, %t, want %s", site, got, ok, role)
			}
		}
	}
	if got := domain.RolePublicationAuthor.Sites(); !slices.Equal(got,
		[]string{"publication_author_explain", "publication_author_propose"}) {
		t.Fatalf("publication author sites = %v", got)
	}
	if got := domain.RoleFindingAdjudicator.Sites(); !slices.Equal(got,
		[]string{"finding_adjudicator", "duplicate_search", "follow_up_filing_author"}) {
		t.Fatalf("finding adjudicator sites = %v", got)
	}
	if got := domain.RoleDriftAuditor.Sites(); !slices.Equal(got, []string{"drift_auditor"}) {
		t.Fatalf("drift auditor sites = %v", got)
	}
	if role := domain.RoleAutomationAdvisor; role.TaskLineEligible() || !slices.Equal(role.Sites(), []string{"automation_integration", "automation_cleanup"}) {
		t.Fatalf("unexpected automation role %v", role)
	}
	if got := domain.RoleTriager.Sites(); !slices.Equal(got, []string{"specifier_triage"}) {
		t.Fatalf("triager sites = %v", got)
	}
	if got := domain.RoleBriefer.Sites(); len(got) != 0 {
		t.Fatalf("briefer names sites %v before its site exists", got)
	}
	if domain.RoleTriager.LaunchShape() != domain.LaunchShapeWardless || domain.RoleTriager.TaskLineEligible() {
		t.Fatal("the triager is a wardless role no task line may choose")
	}
	if lineup, err := domain.ResolveLineup([]domain.PolicyKey{lineupKey("lineup.role.triager")}); err != nil {
		t.Fatalf("a triager lineup line = %v", err)
	} else if line, present := lineup.Line(domain.RoleTriager); !present || line.Names.Enrollment == "" {
		t.Fatalf("the triager's line did not resolve: %+v, %t", line, present)
	}
	for _, notRole := range []domain.RoleName{"", "verification", "researcher", "implementation"} {
		_, inStage := notRole.Stage()
		if notRole.LaunchShape() != "" || inStage || notRole.Sites() != nil {
			t.Fatalf("%q is not a role but has a shape or place", notRole)
		}
	}
	if role, ok := domain.RoleForSite("verification"); ok {
		t.Fatalf("RoleForSite(verification) = %s", role)
	}
}
