package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/inference"
	inferencefake "github.com/freeside-ai/freeside/daemon/internal/inference/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestProductionTerminalSettlesOnlyWhenThisPassCollectedIt(t *testing.T) {
	t.Parallel()
	for name, collected := range map[string]bool{"collected": true, "not collected": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			driver := inferencefake.New()
			driver.Script(inference.DiagnosticSiteID, inferencefake.Script{Response: inference.Response{
				Output:       []byte(`{"probable_cause":"tool failure","explanation":"the stage returned failed"}`),
				ComputeUnits: 2,
			}})
			workflow, run, terminal, _ := newDiagnosticFixture(t, driver)
			if _, err := workflow.recordProductionTerminalWithCompletion(
				t.Context(), run, terminal, false, nil, collected,
			); err != nil {
				t.Fatal(err)
			}
			workflow.waitOffPass()
			var entry store.QueueEntry
			if err := workflow.store.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				entry, err = tx.GetInbox(t.Context(), string(terminal.InvocationID))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if entry.Settled() != collected {
				t.Fatalf("terminal row settled = %v, want %v", entry.Settled(), collected)
			}
		})
	}
}
