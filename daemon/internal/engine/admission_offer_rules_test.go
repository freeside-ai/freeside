package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestAnUnattendedAttemptOnAnUnprovedImageHoldsAsUnprovedNotAsACapabilityRefusal(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	env := &f.engine.admission.environment
	env.OperatingMode, env.ReviewConfigurationDigest = domain.ModeUnattended, "sha256:review-config"
	seedUnattendedAdmissionTrust(t, f.store, env.Base)
	ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	f.engine.admission.backend = imageBoundBackend{RunnerBackend: execfake.RunnerBackend{
		BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff), Caps: exec.NewCapabilitySet(ceiling...),
	}}
	f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	_, admitted, err := f.admitAs(t, domain.RoleSpecifier)
	if admitted || !errors.Is(err, ErrImageNotProved) {
		t.Fatalf("admit on an unproved image with every capability declared = %t, %v; want ErrImageNotProved", admitted, err)
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldBackendNotConformant {
		t.Fatalf("hold reason = %q, %t; want backend_not_conformant", reason, ok)
	}
}

func TestAnAttendedCordonedWriterBindsNoConfigurationDigest(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectExecutionMode(nil)
	f.composeCordon(domain.CordonedCapabilities()...)
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if admission.Backend != string(domain.BackendCordonedHostProcess) || admission.BackendConfigurationDigest != "" {
		t.Fatalf("attended cordoned admission binds %s on %s; want no digest on the cordon",
			admission.BackendConfigurationDigest, admission.Backend)
	}
}
