package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestHostVerificationAdmissionRefusesIDsDerivedFromAnotherRunsSuccessor(t *testing.T) {
	t.Parallel()
	e := hostVerificationEngine(t, domain.ModeAttendedDev, hostVerificationBackend())
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-other"), domain.ReadinessInvalidationBaseAdvanced)
	successor.RunID = "run-other"
	successor.PriorReviewInvocationID = ProductionReviewInvocationID("run-other", 1)

	reentry := newReentryTask("project-reentry", successor)
	reentry.RunID = "run-reentry"
	reentry.PublicationID = successor.PublicationID()
	reentry.VerificationID = reentryVerificationInvocationID(successor)
	handoff := reentry
	handoff.VerificationID = handoffVerificationInvocationID(handoff)

	for name, task := range map[string]productionPublicationTask{
		"re-entry verification": reentry,
		"handoff merge check":   handoff,
	} {
		if _, err := e.admitHostVerification(t.Context(), task); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s of another run's successor: admitHostVerification = %v, want ErrParentKeyMismatch", name, err)
		}
	}
}
