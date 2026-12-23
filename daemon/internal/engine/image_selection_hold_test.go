package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type selectionHoldFixture struct {
	fixture      specificationFixture
	engine       *Engine
	invocationID domain.InvocationID
	selected     domain.ImageRef
	selectErr    error
	bases        []domain.BaseRevision
}

func newSelectionHoldFixture(t *testing.T) *selectionHoldFixture {
	t.Helper()
	return newSelectionHoldFixtureSubmitting(t, specificationFixture.submit)
}

func newSelectionHoldFixtureSubmitting(
	t *testing.T, submit func(specificationFixture, *testing.T),
) *selectionHoldFixture {
	t.Helper()
	f := newSpecificationFixture(t, false, 4)
	driver := f.newDriver(t)
	invocationID := specificationInvocationID("specification-run", 1)
	if err := specifyfake.Script(driver, invocationID, 0, 0, specify.Output{Specification: &specify.Specification{
		Summary: "ready", Body: "# Specification\n\nImplement.", Addressals: []specify.Addressal{},
	}}); err != nil {
		t.Fatal(err)
	}
	submit(f, t)
	h := &selectionHoldFixture{fixture: f, engine: f.newEngine(t, driver), invocationID: invocationID}
	h.engine.selectImage = func(
		_ context.Context, _ domain.InvocationID, base domain.BaseRevision,
	) (domain.ImageRef, error) {
		h.bases = append(h.bases, base)
		return h.selected, h.selectErr
	}
	return h
}

func (h *selectionHoldFixture) dispatch(t *testing.T) int {
	t.Helper()
	started, err := h.engine.dispatchPendingInvocations(t.Context())
	if err != nil {
		t.Fatalf("dispatch = %v, want the pass to continue", err)
	}
	return started
}

func (h *selectionHoldFixture) hold(t *testing.T) (domain.RunHoldObservation, bool) {
	t.Helper()
	var (
		hold  domain.RunHoldObservation
		found bool
	)
	if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		hold, found, err = tx.GetRunHold(t.Context(), "specification-run")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return hold, found
}

func (h *selectionHoldFixture) admission(t *testing.T) (domain.ExecutionAdmission, error) {
	t.Helper()
	var admission domain.ExecutionAdmission
	err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmission(t.Context(), h.invocationID)
		return err
	})
	return admission, err
}

var selectionTestImage = domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64))

func TestPendingBaseFetchHoldsWithoutAReason(t *testing.T) {
	t.Parallel()
	h := newSelectionHoldFixture(t)
	h.selectErr = fmt.Errorf("select project image: %w", ErrBaseInputsPending)
	if started := h.dispatch(t); started != 0 {
		t.Fatalf("started %d while the base was fetched", started)
	}
	if hold, found := h.hold(t); found {
		t.Fatalf("hold = %+v while the base was fetched, want no reason recorded", hold)
	}
	if _, err := h.admission(t); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("admission = %v, want none recorded while the base was fetched", err)
	}

	h.selectErr, h.selected = nil, selectionTestImage
	if started := h.dispatch(t); started != 1 {
		t.Fatalf("started %d once the fetch finished, want 1", started)
	}
	admission, err := h.admission(t)
	if err != nil || *admission.ImageRef != selectionTestImage {
		t.Fatalf("admission image = %q, %v; want the selected image", *admission.ImageRef, err)
	}
	if len(h.bases) != 2 || h.bases[0].BaseSHA == "" || h.bases[1] != h.bases[0] {
		t.Fatalf("selection bases = %+v, want the run's base on both passes", h.bases)
	}
}

type imageBoundBackend struct {
	exec.RunnerBackend
	proved []string
}

func (b imageBoundBackend) ConfigurationDigest() domain.Digest {
	return b.digestFor("")
}

func (b imageBoundBackend) digestFor(image string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte("configuration of " + image)))
}

func (b imageBoundBackend) ConformanceFor(image string) (domain.Digest, exec.CapabilitySet, bool) {
	caps := b.Capabilities()
	proved := slices.Contains(b.proved, image)
	if proved {
		caps[exec.CapNetworklessExport] = struct{}{}
		caps[exec.CapEnforcedProviderEgress] = struct{}{}
	}
	return b.digestFor(image), caps, proved
}

func TestAdmissionRefusesAnImageTheBackendDoesNotProve(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newSelectionHoldFixture(t)
	h.engine.admission.environment.OperatingMode = domain.ModeUnattended
	h.engine.admission.backend = imageBoundBackend{
		RunnerBackend: h.engine.admission.backend,
		proved:        []string{"ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)},
	}
	h.selected = selectionTestImage
	laterRun := domain.RunID("zz-later-run")
	if err := h.fixture.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, domain.Run{
			ID: laterRun, ProjectID: "project-1",
			SpecDigest:   domain.Digest("sha256:" + strings.Repeat("a", 64)),
			PolicyDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
			Stages: []domain.Stage{{
				ID: productionStageID(laterRun), RunID: laterRun,
				Name: productionStageName, Attempts: []domain.Attempt{},
			}},
		})
	}); err != nil {
		t.Fatalf("seed later run: %v", err)
	}
	seedProductionMarker(t, ctx, h.fixture.store, laterRun, productionRequestJSON(
		`"version":"freeside.production-invocation/v3",`+
			`"invocation_id":"inv-implement-zz-later-run",`+
			`"run_id":"zz-later-run","stage_id":"implement-zz-later-run"`,
	))
	if started := h.dispatch(t); started != 0 {
		t.Fatalf("started %d under an unproved image", started)
	}
	requireQuarantineItem(t, ctx, h.fixture.store, laterRun)
	hold, found := h.hold(t)
	if !found || hold.Reason != domain.HoldBackendNotConformant {
		t.Fatalf("hold = %+v, found %t; want backend_not_conformant", hold, found)
	}
	if _, err := h.admission(t); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("admission = %v, want none recorded", err)
	}
}

func (h *selectionHoldFixture) storeHold(t *testing.T, hold domain.RunHoldObservation) {
	t.Helper()
	observed := h.fixture.now.Add(-time.Minute).UTC()
	hold.RunID, hold.FirstObservedAt, hold.LastObservedAt = "specification-run", observed, observed
	if err := h.fixture.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordRunHold(t.Context(), hold)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAStoredImageUpkeepHoldClearsWhenTheAttemptDispatches(t *testing.T) {
	t.Parallel()
	h := newSelectionHoldFixture(t)
	h.storeHold(t, domain.RunHoldObservation{
		Reason:      domain.HoldImageUpkeepPending,
		ImageUpkeep: &domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild},
	})
	h.selected = selectionTestImage
	if started := h.dispatch(t); started != 1 {
		t.Fatalf("started %d, want the attempt", started)
	}
	if hold, found := h.hold(t); found {
		t.Fatalf("hold = %+v after dispatch, want the stored image_upkeep_pending hold cleared", hold)
	}
}

func TestReplayedStartClearsAStoredIdentityParallelismHold(t *testing.T) {
	t.Parallel()
	h := newSelectionHoldFixture(t)
	observed := h.fixture.now.Add(-time.Minute).UTC()
	invocation := h.invocationID
	if err := h.fixture.store.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, kind := range []domain.RunMilestoneKind{
			domain.MilestoneInvocationAdmitted, domain.MilestoneInvocationStarted,
		} {
			if err := tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
				RunID: "specification-run", Kind: kind, InvocationID: &invocation, RecordedAt: observed,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.storeHold(t, domain.RunHoldObservation{Reason: domain.HoldIdentityParallelism})
	h.selected = selectionTestImage
	if started := h.dispatch(t); started != 1 {
		t.Fatalf("started %d, want the attempt", started)
	}
	if hold, found := h.hold(t); found {
		t.Fatalf("hold = %+v after dispatch, want the stored identity_parallelism hold cleared", hold)
	}
}
