package engine

import (
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestUncordonedAdmissionHoldsAHostRefusalOnlyForANamedCordonedOffer(t *testing.T) {
	t.Parallel()
	offer := func(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.ExecutionAdmission {
		return domain.ExecutionAdmission{ExecutionHostID: host, Backend: string(class)}
	}
	daemonCordoned := offer(domain.DaemonHostID, domain.BackendCordonedHostProcess)
	namedCordoned := offer("studio", domain.BackendCordonedHostProcess)
	namedUncordoned := offer("studio", domain.BackendUncordonedDesktopHostProcess)
	namedWarded := offer("studio", domain.BackendFreshVMReadOnlyVolumeHandoff)
	for _, refusal := range []error{
		exec.ErrPreJobRefused, store.ErrBackendNotConformant,
		domain.ErrConformanceConfigurationUnbound, domain.ErrAdmissionConfigurationMismatch,
		domain.ErrAdmissionExceedsConformance,
	} {
		err := fmt.Errorf("start: %w", refusal)
		for name, offers := range map[string][]domain.ExecutionAdmission{
			"named cordoned":                       {namedCordoned},
			"named uncordoned":                     {namedUncordoned},
			"daemon host first, named host second": {daemonCordoned, namedCordoned},
		} {
			if got := holdForHost(err, offers...); !errors.Is(got, ErrCordonNotConformant) || !errors.Is(got, refusal) {
				t.Errorf("%v with %s offers = %v, want it held under ErrCordonNotConformant", refusal, name, got)
			}
		}
		for name, offers := range map[string][]domain.ExecutionAdmission{
			"daemon host cordoned": {daemonCordoned},
			"named warded":         {namedWarded},
		} {
			if got := holdForHost(err, offers...); errors.Is(got, ErrCordonNotConformant) || !errors.Is(got, refusal) {
				t.Errorf("%v with %s offers = %v, want the refusal unheld", refusal, name, got)
			}
		}
	}
	other := errors.New("store fault")
	if got := holdForHost(other, namedCordoned); errors.Is(got, ErrCordonNotConformant) || !errors.Is(got, other) {
		t.Errorf("a refusal of no host's proof = %v, want it unheld", got)
	}
}
