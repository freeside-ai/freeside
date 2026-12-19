package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestCandidateWritersRoomlessWriterHoldsVerification(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{
		string(domain.BackendCredentialFreeHostVerification),
		"backend-naming-no-class",
	} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			writer := f.wardedBeforeRetirement(t, domain.RoleImplementer, domain.ExecutionModeWard)
			var err error
			writer.Backend = backend
			if writer.ID, err = writer.ComputeID(); err != nil {
				t.Fatal(err)
			}
			c := newCheckCandidate(f.recordFirstWriter(t, writer), writer, CordonedCheckPorts{domain.DaemonHostID: exitedPort()})
			set, err := c.rooms(t)
			if !errors.Is(err, errCordonedCheckUnavailable) || !productionPublicationRetryableFailure(err) {
				t.Fatalf("verificationRooms = %v, want a retryable errCordonedCheckUnavailable", err)
			}
			if len(set.rooms) != 0 || set.checks != nil || c.held(t) != nil {
				t.Fatalf("rooms %v, checks %+v, held %+v; want no room and no check", set.rooms, set.checks, c.held(t))
			}
		})
	}
}
