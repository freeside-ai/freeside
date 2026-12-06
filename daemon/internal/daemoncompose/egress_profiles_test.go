package daemoncompose

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestWardCompositionEnforcesExactlyTheProxyProfiles(t *testing.T) {
	t.Parallel()
	want := []domain.EgressProfile{domain.EgressProviderOnly, domain.EgressProviderRegistry}
	if got := wardEnforceableEgressProfiles(); !slices.Equal(got, want) {
		t.Fatalf("enforceable egress profiles = %v, want exactly %v", got, want)
	}
}
