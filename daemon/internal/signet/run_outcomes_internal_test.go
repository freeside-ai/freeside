package signet

import "testing"

func TestRunOutcomePostStatesAreValid(t *testing.T) {
	t.Parallel()
	for _, state := range AllRunOutcomePostStates {
		if !state.valid() {
			t.Errorf("%q is listed but not valid", state)
		}
	}
	if RunOutcomePostState("").valid() {
		t.Error("the zero value is valid")
	}
}
