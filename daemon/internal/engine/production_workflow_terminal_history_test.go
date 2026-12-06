package engine

import (
	"testing"

	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestPendingProductionTerminalSettlesUnderARaisedFloor(t *testing.T) {
	t.Parallel()
	const summary = "the implementation could not be produced"
	f := newFailedImplementationFixture(t, execfake.OutcomeFail, summary)
	f.seedPendingTerminal(t, summary)
	f.specificationFixture = f.withRaisedFloor(t)
	if _, err := f.newEngine(t, f.driver).Reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile under a raised floor: %v", err)
	}
	if !f.terminalSettled(t) {
		t.Fatal("recorded terminal was held by the raised floor; replay must check only the admission record")
	}
}
