package publish

import "testing"

func TestCredentialFindingCodesAreAllValidAndTheZeroCodeIsNot(t *testing.T) {
	t.Parallel()
	seen := map[CredentialFindingCode]bool{}
	for _, code := range AllCredentialFindingCodes {
		if !code.valid() {
			t.Errorf("registered code %q is not valid", code)
		}
		if seen[code] {
			t.Errorf("code %q registered twice", code)
		}
		seen[code] = true
	}
	if CredentialFindingCode("").valid() {
		t.Error("the zero code is valid")
	}
	if CredentialFindingCode("unregistered_finding").valid() {
		t.Error("an unregistered code is valid")
	}
}
