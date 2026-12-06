package cordon

import "testing"

func TestSimDeleteRefusesADeviceNotTheProbes(t *testing.T) {
	t.Parallel()
	if err := (systemOutside{}).simDelete(t.Context(), "freeside-not-the-probes-device"); err == nil {
		t.Fatal("simDelete took a device name outside the probe's own")
	}
}
