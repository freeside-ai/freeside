package engine

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProductionQuarantineNoticeForAcceptsOnlyItsOwnRowClassReason(t *testing.T) {
	t.Parallel()
	for prefix, own := range map[string]string{
		productionTaskMarkerQuarantinePrefix: productionQuarantineTaskMarker,
		productionTaskQuarantinePrefix:       productionQuarantineUnreadableTask,
		productionMarkerQuarantinePrefix:     productionQuarantineUnreadable,
	} {
		if !productionQuarantineNoticeFor(prefix, own) {
			t.Errorf("%s refuses its own reason %q", prefix, own)
		}
		for _, foreign := range []string{
			productionQuarantineTaskMarker, productionQuarantineUnreadableTask, productionQuarantineUnreadable,
		} {
			if foreign != own && productionQuarantineNoticeFor(prefix, foreign) {
				t.Errorf("%s accepts another row class's reason %q", prefix, foreign)
			}
		}
	}
}

func TestQuarantineTaskRowHoldsOnlyARunTheStoreHas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, st := newQuarantineEngine(t, ctx)
	run := productionOwnershipRun("run-task-row")
	seedProductionOwnershipRun(t, ctx, st, run)
	w := &productionPublicationWorkflow{store: st, attention: e.signet}
	if quarantined, err := w.quarantineTaskRow(ctx, "run-unknown"); err != nil || quarantined {
		t.Fatalf("quarantineTaskRow(unknown run) = %t, %v; want the caller's failure to stand", quarantined, err)
	}
	if quarantined, err := w.quarantineTaskRow(ctx, run.ID); err != nil || !quarantined {
		t.Fatalf("quarantineTaskRow(%s) = %t, %v; want it held", run.ID, quarantined, err)
	}
	item, found, err := readProductionQuarantineItem(ctx, st,
		productionQuarantineOccurrenceID(productionTaskQuarantinePrefix, run.ID, 1))
	if err != nil || !found || item.ProjectID != run.ProjectID || item.Status != domain.StatusOpen {
		t.Fatalf("task notice = %#v, %t, %v; want an open notice in project %s", item, found, err, run.ProjectID)
	}
}
