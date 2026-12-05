package publish

import (
	"strings"
	"testing"
)

func TestUnhandledInvocationStateSeparatesForgottenFromUnclassified(t *testing.T) {
	t.Parallel()
	for _, s := range allInvocationStates {
		if !s.valid() {
			t.Errorf("registered state %q is not valid", s)
		}
		if msg := unhandledInvocationState(s).Error(); !strings.Contains(msg, "is unhandled") {
			t.Errorf("registered state %q message = %q, want it reported as unhandled", s, msg)
		}
	}
	for _, s := range []invocationState{"", "quarantined"} {
		if s.valid() {
			t.Errorf("unregistered state %q is valid", s)
		}
		if msg := unhandledInvocationState(s).Error(); !strings.Contains(msg, "is not one of") {
			t.Errorf("unregistered state %q message = %q, want it reported as unclassified", s, msg)
		}
	}
}
