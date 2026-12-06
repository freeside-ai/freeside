package domain

import "testing"

func TestHealthAndRejectionEnumValidity(t *testing.T) {
	for _, f := range AllDaemonFeatures {
		if !f.valid() {
			t.Errorf("feature %q not valid", f)
		}
	}
	if DaemonFeature("").valid() {
		t.Error("zero feature is valid")
	}
	for _, r := range AllCommandRequestRejectionReasons {
		if !r.valid() {
			t.Errorf("reason %q not valid", r)
		}
	}
	if CommandRequestRejectionReason("").valid() {
		t.Error("zero reason is valid")
	}
}
