package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestAnAcceptedRetryOnAClosedOrStoppedTaskStartsNothing(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, f specificationFixture){
		"stopped": stopSpecificationTask,
		"closed": func(t *testing.T, f specificationFixture) {
			closeWorkflowForTest(t, f.store, "specification-run", false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSpecificationFixture(t, true, 3)
			driver := f.newDriver(t)
			e := f.newEngine(t, driver)
			f.submit(t)
			failSpecificationIteration(t, f, driver, e, 1)
			card, snapshot := f.item(t, specificationFailureItemID(specificationInvocationID("specification-run", 1)))
			if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
				CommandID: "retry-specification", DeviceID: "device-1", ExpectedEntityVersion: snapshot.EntityVersion,
				Payload: signet.DecisionPayload{ItemID: card.ID, Action: domain.ActionRetry, ItemVersion: card.ItemVersion},
			}); err != nil {
				t.Fatal(err)
			}
			end(t, f)
			before := f.revision(t)
			if made, err := e.reconcileFailureRetries(t.Context()); err != nil || made != 0 {
				t.Fatalf("retry pass on a %s task = %d, %v; want nothing and no error", name, made, err)
			}
			if after := f.revision(t); after != before {
				t.Fatalf("the retry pass on a %s task moved the store revision from %d to %d", name, before, after)
			}
		})
	}
}
