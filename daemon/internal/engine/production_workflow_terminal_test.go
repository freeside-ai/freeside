package engine

import (
	"encoding/json"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestProductionTerminalRecordWithoutCauseKeepsItsPreCauseBytes(t *testing.T) {
	t.Parallel()
	const preCause = `{"invocation_id":"inv-implement-run-1","run_id":"run-1",` +
		`"stage_id":"implement-run-1","status":"failed","summary":"driver failed"}`
	got, err := json.Marshal(productionTerminalRecord{
		InvocationID: productionInvocationID("run-1"), RunID: "run-1",
		StageID: productionStageID("run-1"), Status: exec.StatusFailed, Summary: "driver failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != preCause {
		t.Fatalf("terminal record without cause or quota refusal = %s, want the pre-cause bytes %s", got, preCause)
	}
}
