package credential

import "testing"

func TestIntegritySkipReasonRegistration(t *testing.T) {
	t.Parallel()
	for _, reason := range AllIntegritySkipReasons {
		if !reason.valid() {
			t.Errorf("registered skip reason %q is not valid", reason)
		}
	}
	if IntegritySkipReason("").valid() || IntegritySkipReason("unregistered").valid() {
		t.Error("an unregistered skip reason is valid")
	}
}
