package domain_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestUncordonedCapabilitiesIsNilForAClassThatIsNotUncordoned(t *testing.T) {
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendFreshVMReadOnlyVolumeHandoff,
		domain.BackendCredentialFreeHostVerification,
		domain.BackendCordonedHostProcess,
	} {
		if got := domain.UncordonedCapabilities(class); got != nil {
			t.Errorf("UncordonedCapabilities(%s) = %v, want nil", class, got)
		}
	}
}

func TestUncordonedCapabilitiesReturnsASnapshotTheCallerMayKeep(t *testing.T) {
	class := domain.BackendUncordonedSimulatorHostProcess
	first := domain.UncordonedCapabilities(class)
	first[0] = domain.CapDetachableWorkspace

	if second := domain.UncordonedCapabilities(class); second.Has(domain.CapDetachableWorkspace) {
		t.Fatalf("UncordonedCapabilities = %v after a caller edited an earlier result", second)
	}
}
