package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestARetryIterationDispatchWouldQuarantineIsRefused(t *testing.T) {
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
	before := f.revision(t)
	_, err := retrySpecificationRun(t.Context(), f.store, SpecificationRetrySpec{
		SpecificationRunID: "specification-run", Reason: retryReason,
	}, "retry-specification")
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("a command's retry under another reason = %v, want ErrParentKeyMismatch", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("a refused retry moved the store revision from %d to %d", before, after)
	}
	if _, err := retrySpecificationRun(t.Context(), f.store, SpecificationRetrySpec{
		SpecificationRunID: "specification-run", Reason: operatorSpecificationRetryReason("retry-specification"),
	}, "retry-specification"); err != nil {
		t.Fatalf("the command's own retry = %v", err)
	}
}
