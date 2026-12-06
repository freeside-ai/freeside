package signet_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (f corpusFixture) seedTerminalRun(
	t *testing.T, runID domain.RunID, invocation domain.InvocationID,
	terminal, observed domain.ObservedInvocationStatus,
) {
	t.Helper()
	ctx := context.Background()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, invocation)))
	})
	admission := f.seedAdmission(t, runID, corpusStageID(runID), corpusAttempt(runID, invocation).ID, invocation)
	f.seedExport(t, admission)
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestoneTerminalRecorded, InvocationID: &invocation,
		Terminal: ptr(terminal), RecordedAt: f.at.Add(2 * time.Hour),
	})
	live := observed == domain.ObservedStatusRunning
	f.observe(t, domain.InvocationObservation{
		InvocationID: invocation, RunID: runID, Status: observed,
		Live: live, ObservedAt: f.at.Add(2 * time.Hour),
	})
}

func (f corpusFixture) seedObservationBindingFailureRun(t *testing.T, runID domain.RunID) {
	t.Helper()
	ctx := context.Background()
	owned := domain.InvocationID("inv-owned-" + string(runID))
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, owned)))
	})
	f.observe(t, domain.InvocationObservation{
		InvocationID: domain.InvocationID("inv-stranger-" + string(runID)), RunID: runID,
		Status: domain.ObservedStatusRunning, Live: false, ObservedAt: f.at,
	})
}

func TestHTTPBootstrapExcludesDamagedRunReturns200(t *testing.T) {
	t.Parallel()
	f := newCorpusFixture(t)
	f.seedAuthIdentity(t)
	f.seedTerminalRun(t, "run-healthy", "inv-healthy", domain.ObservedStatusCompleted, domain.ObservedStatusCompleted)
	f.seedObservationBindingFailureRun(t, "run-damaged")

	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	response := authenticatedRequest(t, handler, http.MethodGet, "/sync/bootstrap", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("bootstrap status = %d body=%s, want 200", response.Code, response.Body.String())
	}
	var bootstrap signet.BootstrapSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &bootstrap); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	if len(bootstrap.Runs) != 1 || bootstrap.Runs[0].Run.ID != "run-healthy" {
		t.Fatalf("bootstrap runs = %+v, want only run-healthy", bootstrap.Runs)
	}
}
