package engine

import (
	"context"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestOwnershipRetiresTheMarkerNoticeWithoutAPublicationTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		marker    string
		wantOwned bool
	}{
		"marker removed": {},
		"marker reads again": {
			marker: productionV2RequestJSON(`"invocation_id":"inv-implement-run-release",` +
				`"run_id":"run-release","stage_id":"implement-run-release"`),
			wantOwned: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, st := newQuarantineEngine(t, ctx)
			run := productionOwnershipRun("run-release")
			seedProductionOwnershipRun(t, ctx, st, run)
			if tc.marker != "" {
				seedProductionMarker(t, ctx, st, run.ID, tc.marker)
			}
			if err := recordProductionQuarantine(
				ctx, st, e.signet, productionMarkerQuarantinePrefix, run.ID, run.ProjectID,
				productionQuarantineUnreadable,
			); err != nil {
				t.Fatal(err)
			}

			owned, err := e.ownsProductionRun(ctx, run)
			if err != nil || owned != tc.wantOwned {
				t.Fatalf("ownership = %v, %v; want %v", owned, err, tc.wantOwned)
			}
			if item := requireQuarantineItem(t, ctx, st, run.ID); item.Status != domain.StatusSuperseded {
				t.Fatalf("marker notice after the hold ended = %s, want superseded", item.Status)
			}
		})
	}
}
