package engine

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func checkFailureReentryClaimsRecord(names ...string) domain.RequiredCheckFailure {
	jobs := make([]domain.CheckFailureJob, 0, len(names))
	for _, name := range names {
		jobs = append(jobs, domain.CheckFailureJob{Name: name})
	}
	return domain.RequiredCheckFailure{HeadSHA: "head", Jobs: jobs}
}

func TestNamesCardJobsAcceptsOnlyTheCardsLeadingJobsInOrder(t *testing.T) {
	t.Parallel()
	card := []string{"build", "test", "lint"}
	for _, accepted := range [][]string{{"build"}, {"build", "test"}, {"build", "test", "lint"}} {
		if !namesCardJobs(checkFailureReentryClaimsRecord(accepted...), card) {
			t.Errorf("namesCardJobs(%v) = false, want the card's leading jobs accepted", accepted)
		}
	}
	for _, refused := range [][]string{nil, {"test"}, {"test", "build"}, {"build", "test", "lint", "extra"}} {
		if namesCardJobs(checkFailureReentryClaimsRecord(refused...), card) {
			t.Errorf("namesCardJobs(%v) = true, want it refused", refused)
		}
	}
}

func TestCheckFailureStopReasonNamesTheFailedJobsAndWhy(t *testing.T) {
	t.Parallel()
	reason := checkFailureStopReason(checkFailureReentryClaimsRecord("build", "test"), "the review bound is spent")
	for _, want := range []string{`"build"`, `"test"`, "the review bound is spent", "head"} {
		if !strings.Contains(reason, want) {
			t.Errorf("stop reason %q does not name %s", reason, want)
		}
	}
}
