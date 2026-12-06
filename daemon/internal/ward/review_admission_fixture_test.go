package ward

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func testReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	admission := testRecordedReviewAdmission(runID)
	admission.AuthIdentityID = "codex-reviewer"
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "gpt-5.2-codex", "high"
	return admission
}

func testClaudeReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	admission := testRecordedReviewAdmission(runID)
	admission.AuthIdentityID = "claude-reviewer"
	admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "claude-opus-4-8", "high"
	return admission
}

func testRecordedReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	return fake.ReviewAdmission(domain.RoleReviewer, runID, "review-fixture")
}

func testSourceReviewAdmission(runID domain.RunID, sourceConfig CodexReviewSourceConfig) domain.ReviewAdmission {
	admission := testRecordedReviewAdmission(runID)
	admission.AuthIdentityID = sourceConfig.AuthIdentityID
	admission.AgentBinding.RouteModelID = sourceConfig.Review.Model
	admission.AgentBinding.NativeEffort = sourceConfig.Review.ReasoningEffort
	return admission
}
