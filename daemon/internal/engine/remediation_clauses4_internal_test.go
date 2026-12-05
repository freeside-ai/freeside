package engine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRemediationAuthenticationHoldsTheRequestToTheExactEffectiveSet(t *testing.T) {
	t.Parallel()
	f := newDriftAuditFixture(t, driftAuditFixtureOptions{
		policy: map[string]string{"review.drift_audit_after": ""},
	})
	f.script(fake.DriftAuditStuck)
	f.reconcile(t)
	state := f.state(t)
	requireOrdinaryRound(t, state)
	widened := state.request
	widened.FindingIDs = append(slices.Clone(widened.FindingIDs), fake.DriftAuditFindingID)
	slices.Sort(widened.FindingIDs)
	payload, err := encodeRemediationRequest(widened)
	if err != nil {
		t.Fatal(err)
	}
	putProductionInvocationMarker(t, f, state.request.RunID)
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(f.ctx, string(state.request.InvocationID))
		if err != nil {
			return err
		}
		if _, err := authenticateRemediationInvocationTransition(
			f.ctx, tx, entry, state.request.RunID, state.request.StageID,
		); err != nil {
			t.Fatalf("authenticate the effective set: %v", err)
		}
		entry.Payload = payload
		if _, err := authenticateRemediationInvocationTransition(
			f.ctx, tx, entry, state.request.RunID, state.request.StageID,
		); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("authenticate a set the routes never chose = %v, want ErrParentKeyMismatch", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func putProductionInvocationMarker(t *testing.T, f *driftAuditFixture, runID domain.RunID) {
	t.Helper()
	if err := f.store.Write(f.ctx, func(tx *store.WriteTx) error {
		run, err := tx.GetRun(f.ctx, runID)
		if err != nil {
			return err
		}
		specification, err := domain.NewArtifact(domain.ArtifactInput{
			ID: domain.ArtifactID("production-input-" + string(run.ID)), Type: domain.ArtifactKindSpecification,
			Digest: run.SpecDigest,
			Provenance: domain.Provenance{
				ProducerClass: domain.ProducerDaemon, ProducerInvocationID: "submit-specification",
				HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
			},
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaTextMarkdown, SizeBytes: 10, CreatedAt: time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC),
				Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
			},
		}, nil)
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(f.ctx, specification); err != nil {
			return err
		}
		marker, err := json.Marshal(productionInvocationRequest{
			Version: productionInvocationRequestVersion, InvocationID: productionInvocationID(run.ID),
			RunID: run.ID, StageID: productionStageID(run.ID), Publication: f.task.Publication,
		})
		if err != nil {
			return err
		}
		_, _, err = tx.EnqueueOutbox(
			f.ctx, string(productionInvocationID(run.ID)), KindProductionInvocationRequested, marker)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
