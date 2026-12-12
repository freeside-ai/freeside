package runnerio

import "testing"

func TestRecoveryOutcomeEnum(t *testing.T) {
	t.Parallel()
	for _, o := range AllRecoveryOutcomes {
		if !o.valid() {
			t.Errorf("registered outcome %q reports invalid", o)
		}
	}
	if RecoveryOutcome("").valid() {
		t.Error("zero RecoveryOutcome reports valid")
	}
}
