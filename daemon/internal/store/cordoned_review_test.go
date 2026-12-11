package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestTheMovesClassCheckRefusesAnAttendedDaemonsProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStoreAt(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	proof := store.CordonedReviewProof{
		OperatingMode: domain.ModeAttendedDev,
		Capabilities:  exec.NewCapabilitySet(domain.CordonedCapabilities()...).Snapshot(),
	}
	err := s.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireCordonedClassConformant(ctx, domain.DaemonHostID, proof)
	})
	if !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("class check of an attended daemon = %v, want a not-conformant refusal", err)
	}
}
