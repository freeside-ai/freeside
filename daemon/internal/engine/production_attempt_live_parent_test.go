package engine

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestAReattemptStartsOnlyFromAParentRunThatHasEnded(t *testing.T) {
	t.Parallel()
	f := newFailedImplementationCampaignFixtureScript(t, execfake.StageScript{
		Outcome: execfake.OutcomeFail,
		Result:  exec.StageResult{Summary: "the implementation failed"},
	})
	spec := ProductionReattemptSpec{ParentRunID: f.run.ID, Reason: "Retry after the provider outage."}
	live, err := ReattemptProductionRun(t.Context(), f.store, spec)
	if err == nil || !strings.Contains(err.Error(), "live") {
		t.Fatalf("reattempt of a live run = %+v, %v; want it refused as live", live.Run.Run.ID, err)
	}
	f.collect(t, f.run, f.attempt)
	ended, err := ReattemptProductionRun(t.Context(), f.store, spec)
	if err != nil || !ended.Created {
		t.Fatalf("reattempt of the ended run = created %t, %v; want a new attempt", ended.Created, err)
	}
}
