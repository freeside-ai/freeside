package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const studio domain.ExecutionHostID = "a-studio"

func setHostCondition(
	t *testing.T, st *store.Store, host domain.ExecutionHostID, condition domain.ExecutionHostCondition,
) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(t.Context(), host, condition, agentTestAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func heldLaunches(t *testing.T, st *store.Store, host domain.ExecutionHostID) int {
	t.Helper()
	var held int
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		launches, err := tx.ExecutionHostLaunches(t.Context(), host)
		held = len(launches)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func newUnstartedOnStudio(t *testing.T) cordonedImplementer {
	t.Helper()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	bound := boundCordon{RunnerBackend: c.cordon, digest: domain.Digest("sha256:" + strings.Repeat("5", 64))}
	addRunnerHost(t, c.store, studio)
	proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		ConfigurationDigest: bound.ConfigurationDigest(), Capabilities: domain.CordonedCapabilities(),
		ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(ctx, studio, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.engine.admission.cordons = map[domain.ExecutionHostID]hostCordon{
		studio: {backend: bound, configurationDigest: bound.ConfigurationDigest()},
	}
	c.engine.driver = &failFirstStart{StageDriver: c.engine.driver}
	if _, err := c.engine.Reconcile(ctx); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	if heldLaunches(t, c.store, studio) != 1 {
		t.Fatal("the attempt isn't held by a-studio")
	}
	return c
}

func TestLostHostsUnstartedAttemptIsNeverMoved(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(*testing.T, cordonedImplementer){
		"blocked": blockUnattended,
		"attended": func(_ *testing.T, c cordonedImplementer) {
			c.engine.admission.environment.OperatingMode = domain.ModeAttendedDev
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newUnstartedOnStudio(t)
			hold(t, c)
			wantEndedOnItsHost(t, c)
		})
	}
}

func blockUnattended(t *testing.T, c cordonedImplementer) {
	t.Helper()
	ctx := t.Context()
	posture := domain.HealthPostureBlocking
	blocker, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "held-path-system-health", ProjectID: "project-1",
		Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            "test global unattended hold",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		Posture: &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, blocker)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAbandonedUnstartedAttemptFreesItsHost(t *testing.T) {
	t.Parallel()
	c := newUnstartedOnStudio(t)
	setHostCondition(t, c.store, studio, domain.ExecutionHostUnreachable)
	setHostCondition(t, c.store, studio, domain.ExecutionHostLost)
	closeWorkflowForTest(t, c.store, c.runID, false)
	if _, err := c.engine.dispatchPendingInvocations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, started := c.driver.StartSpec(c.id); started || heldLaunches(t, c.store, studio) != 0 {
		t.Errorf("started %t and a-studio holds %d launches, want neither", started, heldLaunches(t, c.store, studio))
	}
}

func wantEndedOnItsHost(t *testing.T, c cordonedImplementer) {
	t.Helper()
	ctx := t.Context()
	setHostCondition(t, c.store, studio, domain.ExecutionHostUnreachable)
	setHostCondition(t, c.store, studio, domain.ExecutionHostLost)
	c.engine.admission.cordons = daemonCordon(c.cordon)
	c.engine.startAuthority = func(context.Context, domain.InvocationID, exec.StartSpec) error {
		t.Error("the start authority was asked about a lost host's attempt")
		return domain.ErrAdmissionConfigurationMismatch
	}
	if started, err := c.engine.dispatchPendingInvocations(ctx); err != nil || started != 1 {
		t.Fatalf("dispatch = %d, %v; want the attempt handed to the driver", started, err)
	}
	spec, started := c.driver.StartSpec(c.id)
	if !started || spec.ExecutionHostID != studio {
		t.Fatalf("started %t on %q, want the attempt's own host", started, spec.ExecutionHostID)
	}
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		superseded, err := tx.ListSupersededExecutionAdmissions(ctx, c.id)
		if len(superseded) != 0 {
			t.Errorf("the attempt was admitted again: %+v", superseded)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, c.store, c.runID); hold != nil {
		t.Errorf("hold = %+v, want none", hold)
	}
}

func TestLossOnANamedHostRaisesItsCard(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFailedImplementationFixtureCore(t, stillRunning, true, failedImplementationSpecification,
		func(f specificationFixture, engine *Engine) {
			engine.admission.cordons = daemonCordon(execfake.RunnerBackend{
				BackendName: string(domain.BackendCordonedHostProcess),
			})
			setUncordoned(engine, true, false)
			addRunnerHost(t, f.store, studio)
		})
	f.collect(t, f.run, f.attempt)
	if heldLaunches(t, f.store, studio) != 1 || f.hasCard(t, f.attempt.InvocationID) {
		t.Fatal("a running attempt lost its place or raised a card")
	}
	retry := ProductionReattemptSpec{ParentRunID: f.run.ID, Reason: "try again"}
	if _, err := ReattemptProductionRun(ctx, f.store, retry); err == nil {
		t.Fatal("a running attempt was retried")
	}

	f = f.restart(t)
	f.preRecordOutcome(t, domain.ExecutionOutcomeLost, "")
	f.collect(t, f.run, f.attempt)
	if held := heldLaunches(t, f.store, studio); held != 0 {
		t.Errorf("the host still holds %d launches", held)
	}
	if _, found := f.attemptRun(t, 2); found {
		t.Error("the lost attempt was re-run with nobody asked")
	}
	var card domain.AttentionItem
	if err := f.store.Read(ctx, func(tx *store.ReadTx) (err error) {
		card, err = tx.GetAttentionItem(ctx, f.failureItemID())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if card.Status != domain.StatusOpen || !card.Offers(domain.ActionRetry) {
		t.Errorf("card is %s and offers %v, want an open retry", card.Status, card.RequestedDecision)
	}
	if _, err := ReattemptProductionRun(ctx, f.store, retry); err != nil {
		t.Errorf("retry = %v", err)
	}
}
