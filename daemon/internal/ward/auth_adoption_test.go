package ward

import (
	"context"
	"testing"
)

func TestObserveSetupTokenVolumeRefusesAnUnpinnedExporter(t *testing.T) {
	t.Parallel()
	f := newFakeRuntime(t)
	authorized := 0
	authorize := func(context.Context, RuntimeResourceNames) error {
		authorized++
		return nil
	}
	_, err := ObserveSetupTokenVolume(f, "registry.test/exporter", authorize)(t.Context(), "freeside-auth-claude-main")
	if err == nil || authorized != 0 || f.callCount() != 0 {
		t.Fatalf("observe with an unpinned exporter = %v after %d authorizations and %d runtime calls, want a refusal before either", err, authorized, f.callCount())
	}
}
