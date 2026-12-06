//go:build !darwin || !cgo

package cordon

import (
	"errors"
	"strings"
	"testing"
)

func TestRunStandInShowsNoWindowWithoutMacOSAndCgo(t *testing.T) {
	t.Parallel()
	if code := RunStandIn([]string{"/tmp/stand-in.log"}, strings.NewReader("")); code != 1 {
		t.Errorf("RunStandIn = %d, want 1", code)
	}
	var d systemDesktop
	if _, err := d.capture(1); !errors.Is(err, errProbeUnsupported) {
		t.Errorf("capture = %v", err)
	}
	if err := d.click(1, 1); !errors.Is(err, errProbeUnsupported) {
		t.Errorf("click = %v", err)
	}
	if err := d.typeText("x"); !errors.Is(err, errProbeUnsupported) {
		t.Errorf("typeText = %v", err)
	}
}
