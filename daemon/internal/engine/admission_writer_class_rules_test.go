package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestTheSimulatorAndDesktopSettingsNeverMoveAWardedWriter(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	base := f.engine.admission.environment.Base
	warded := domain.BackendFreshVMReadOnlyVolumeHandoff
	class, err := f.engine.writerClass(t.Context(), f.binding.run, ProjectAuthority{
		Repo: base.Repo, RepositoryID: base.RepositoryID, BaseRef: base.BaseRef,
		ExecutionMode: new(domain.ExecutionModeWard), Simulator: true, DesktopControl: true,
	})
	if err != nil || class != warded {
		t.Fatalf("warded project with both settings on resolves %q, %v; want %q", class, err, warded)
	}
}
