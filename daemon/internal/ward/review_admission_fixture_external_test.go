package ward_test

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func testReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	admission := fake.ReviewAdmission(domain.RoleReviewer, runID, "review-fixture")
	admission.AuthIdentityID = "codex-reviewer"
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "gpt-5.2-codex", "high"
	return admission
}
