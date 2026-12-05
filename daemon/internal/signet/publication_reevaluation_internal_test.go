package signet

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestPublicationReevaluationBlockedMilestoneIdentityInvertsEveryRunID(t *testing.T) {
	t.Parallel()
	for _, runID := range []domain.RunID{"run-1", "run/with/slashes", "run with spaces"} {
		invocation := PublicationReevaluationBlockedMilestoneInvocationID(runID, "command/with/slash")
		gotRunID, gotCommandID, ok := publicationReevaluationBlockedMilestoneCoordinates(invocation)
		if !ok || gotRunID != runID || gotCommandID != "command/with/slash" {
			t.Fatalf("%q round trip = %q, %q, %t", invocation, gotRunID, gotCommandID, ok)
		}
	}
	for _, malformed := range []domain.InvocationID{
		"production-publication/cnVuLTE/command",
		domain.InvocationID(publicationReevaluationMilestonePrefix + "cnVuLTE"),
		domain.InvocationID(publicationReevaluationMilestonePrefix + "/command"),
		domain.InvocationID(publicationReevaluationMilestonePrefix + "cnVuLTE/"),
		domain.InvocationID(publicationReevaluationMilestonePrefix + "cnVuLTF/command"),
	} {
		if _, _, ok := publicationReevaluationBlockedMilestoneCoordinates(malformed); ok {
			t.Fatalf("malformed milestone invocation %q accepted", malformed)
		}
	}
}
