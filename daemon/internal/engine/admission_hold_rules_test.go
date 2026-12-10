package engine

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestACordonedWriterWithNoCordonHoldsOnItBeforeItsImage(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectExecutionMode(nil)
	f.engine.selectImage = func(
		context.Context, domain.InvocationID, domain.BaseRevision, *domain.ImageUpkeepRefusal,
	) (domain.ImageRef, error) {
		return "", &ImageUpkeepPendingError{Hold: domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild}}
	}
	_, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if admitted || !errors.Is(err, ErrCordonNotConformant) {
		t.Fatalf("admit = %t, %v; want ErrCordonNotConformant", admitted, err)
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldBackendNotConformant {
		t.Fatalf("hold reason = %q, %t; want backend_not_conformant", reason, ok)
	}
}

func TestAnUnattendedAdmissionRefusesAReviewConfigurationItsProfileDoesNotPin(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	env := &f.engine.admission.environment
	env.OperatingMode = domain.ModeUnattended
	seedUnattendedAdmissionTrust(t, f.store, env.Base)
	env.ReviewConfigurationDigest = "sha256:another-review-config"
	ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	f.engine.admission.backend = imageBoundBackend{
		RunnerBackend: execfake.RunnerBackend{
			BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff), Caps: exec.NewCapabilitySet(ceiling...),
		},
		proved: []string{string(env.ImageRef)},
	}
	f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	if _, admitted, err := f.admitAs(t, domain.RoleSpecifier); admitted ||
		!errors.Is(err, domain.ErrReviewConfigurationUnapproved) {
		t.Fatalf("admit = %t, %v; want ErrReviewConfigurationUnapproved", admitted, err)
	}
}

func TestNamedHostsAndHostConfigurationsApplyOnlyAfterWithAdmission(t *testing.T) {
	t.Parallel()
	configuration := func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest { return "" }
	for name, option := range map[string]Option{
		"WithNamedHosts":         WithNamedHosts([]domain.ExecutionHostID{"studio"}),
		"WithHostConfigurations": WithHostConfigurations(configuration),
	} {
		if err := option(&Engine{}); err == nil {
			t.Errorf("%s before WithAdmission = nil, want a refusal", name)
		}
	}
}

func TestNamedHostsAreKeptInIDOrder(t *testing.T) {
	t.Parallel()
	engine := &Engine{admission: &admitter{}}
	if err := WithNamedHosts([]domain.ExecutionHostID{"studio", "attic", "loft"})(engine); err != nil {
		t.Fatal(err)
	}
	want := []domain.ExecutionHostID{"attic", "loft", "studio"}
	if !slices.Equal(engine.admission.namedHosts, want) {
		t.Fatalf("named hosts = %v, want %v", engine.admission.namedHosts, want)
	}
}
