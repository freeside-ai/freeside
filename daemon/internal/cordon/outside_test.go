package cordon

import "testing"

func TestSimDeleteRefusesADeviceNotTheProbes(t *testing.T) {
	t.Parallel()
	if err := (systemOutside{}).simDelete(t.Context(), "freeside-not-the-probes-device"); err == nil {
		t.Fatal("simDelete took a device name outside the probe's own")
	}
}

func TestOwnEnvVarRefusesOtherVariables(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"", "PATH", "DYLD_INSERT_LIBRARIES", probeEnvPrefix,
		"X" + probeEnvPrefix + "A", probeEnvPrefix + "A=1", probeEnvPrefix + "A B", probeEnvPrefix + "A\n",
	} {
		if err := ownEnvVar(name); err == nil {
			t.Errorf("ownEnvVar(%q) accepted", name)
		}
		if _, err := (systemOutside{}).getEnv(t.Context(), name); err == nil {
			t.Errorf("getEnv(%q) accepted", name)
		}
		if err := (systemOutside{}).setEnv(t.Context(), name, "v"); err == nil {
			t.Errorf("setEnv(%q) accepted", name)
		}
		if err := (systemOutside{}).unsetEnv(t.Context(), name); err == nil {
			t.Errorf("unsetEnv(%q) accepted", name)
		}
	}
	if err := ownEnvVar(probeEnvPrefix + "SET_ABC123"); err != nil {
		t.Fatal(err)
	}
}
