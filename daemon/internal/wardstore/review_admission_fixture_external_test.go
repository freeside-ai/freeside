package wardstore_test

import (
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func testReviewAdmission(runID domain.RunID) domain.ReviewAdmission {
	return fake.ReviewAdmission(domain.RoleReviewer, runID, "review-fixture")
}
