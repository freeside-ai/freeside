//go:build darwin && cgo

package cordon

import "testing"

func TestReachConsentEndsBeforeTheAttemptsOwnLimit(t *testing.T) {
	t.Parallel()
	if consentTimeout >= allowedCommandTimeout {
		t.Fatalf("the Automation prompt waits %s, not under the attempt's %s", consentTimeout, allowedCommandTimeout)
	}
}
