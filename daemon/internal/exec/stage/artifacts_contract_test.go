package stage

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/contract"
)

type stubArtifactsHarness struct{ artifacts *stubArtifacts }

func (h *stubArtifactsHarness) PrepareInvocation(*testing.T, domain.InvocationID) {}

func (h *stubArtifactsHarness) RecordClaims(
	_ *testing.T, id domain.InvocationID, claims []domain.AgentClaim,
) error {
	return h.artifacts.RecordClaims(context.Background(), id, claims)
}

func (h *stubArtifactsHarness) ReadClaims(
	_ *testing.T, id domain.InvocationID,
) ([]domain.AgentClaim, bool, error) {
	h.artifacts.mu.Lock()
	defer h.artifacts.mu.Unlock()
	claims, ok := h.artifacts.claims[id]
	return claims, ok, nil
}

func (h *stubArtifactsHarness) IsConflict(err error) bool {
	return errors.Is(err, errStubClaimConflict)
}

func TestArtifactsContract(t *testing.T) {
	contract.RunArtifactsContract(t, contract.ArtifactsFactory{
		New: func(*testing.T) contract.ArtifactsHarness {
			return &stubArtifactsHarness{artifacts: newStubArtifacts()}
		},
	})
}

var _ contract.ArtifactsHarness = (*stubArtifactsHarness)(nil)
