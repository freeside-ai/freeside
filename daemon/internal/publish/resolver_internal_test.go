package publish

import (
	"strings"
	"testing"
)

func TestResolutionFailureReasonsAreAClosedVocabulary(t *testing.T) {
	t.Parallel()
	for _, reason := range AllResolutionFailureReasons {
		if !reason.valid() {
			t.Fatalf("registered reason %q is not valid", reason)
		}
		failure := &ResolutionFailure{RegistrationID: 501, ExpectedOwner: "operator", Reason: reason}
		if !strings.HasSuffix(failure.Error(), ": "+string(reason)) {
			t.Fatalf("Error() = %q, want it to name %q", failure.Error(), reason)
		}
	}
	for _, reason := range []ResolutionFailureReason{"", "attacker supplied text"} {
		failure := &ResolutionFailure{RegistrationID: 501, ExpectedOwner: "operator", Reason: reason}
		if reason.valid() || !strings.HasSuffix(failure.Error(), ": invalid failure reason") ||
			(reason != "" && strings.Contains(failure.Error(), string(reason))) {
			t.Fatalf("unregistered reason %q: valid = %t, Error() = %q", reason, reason.valid(), failure.Error())
		}
	}
}
