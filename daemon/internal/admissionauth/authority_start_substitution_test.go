package admissionauth_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestAStartSpecCannotSwapItsAdmissionsClassOrImage(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendFreshVMReadOnlyVolumeHandoff,
		domain.BackendCordonedHostProcess,
		domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			f := newCollectFixture(t, class)
			id := f.admission.InvocationID
			if err := f.authority.AuthenticateStart(t.Context(), id, exec.StartSpecFromAdmission(f.admission)); err != nil {
				t.Fatalf("the admission's own spec: %v", err)
			}
			for _, other := range append([]domain.RunnerBackendClass{""}, domain.AllRunnerBackendClasses...) {
				if other == class {
					continue
				}
				spec := exec.StartSpecFromAdmission(f.admission)
				spec.BackendClass = other
				if err := f.authority.AuthenticateStart(t.Context(), id, spec); !errors.Is(err, domain.ErrParentKeyMismatch) {
					t.Errorf("spec under class %q = %v, want ErrParentKeyMismatch", other, err)
				}
			}
			for name, image := range map[string]*domain.ImageRef{
				"no image":      nil,
				"another image": new(domain.ImageRef("example/agent@sha256:" + strings.Repeat("b", 64))),
			} {
				spec := exec.StartSpecFromAdmission(f.admission)
				spec.ImageRef = image
				if err := f.authority.AuthenticateStart(t.Context(), id, spec); !errors.Is(err, domain.ErrParentKeyMismatch) {
					t.Errorf("spec with %s = %v, want ErrParentKeyMismatch", name, err)
				}
			}
		})
	}
}
