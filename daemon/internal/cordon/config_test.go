package cordon

import (
	"slices"
	"testing"
)

func TestABackendKeepsItsConfigurationWhenTheCallerChangesItsSlices(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	want := cfg.clone()
	b, err := New(cfg, &fakeSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	digest := b.ConfigurationDigest()
	cfg.ProtectedRoots[0] += "-moved"
	cfg.ReservedPorts[0]++
	cfg.Path[0] = "/sbin"
	if !slices.Equal(b.cfg.ProtectedRoots, want.ProtectedRoots) || !slices.Equal(b.cfg.ReservedPorts, want.ReservedPorts) ||
		!slices.Equal(b.cfg.Path, want.Path) || b.ConfigurationDigest() != digest {
		t.Fatalf("the backend's configuration followed the caller's change: %+v", b.cfg)
	}
}
