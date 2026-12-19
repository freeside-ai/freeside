package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func observeProductionRun(t *testing.T, st *store.Store, runID domain.RunID) domain.RunObservation {
	t.Helper()
	var observation domain.RunObservation
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		observation, err = tx.ObserveRun(context.Background(), runID)
		return err
	}); err != nil {
		t.Fatalf("observe run %s: %v", runID, err)
	}
	return observation
}

func milestoneKinds(o domain.RunObservation) []domain.RunMilestoneKind {
	kinds := make([]domain.RunMilestoneKind, 0, len(o.Milestones))
	for _, m := range o.Milestones {
		kinds = append(kinds, m.Kind)
	}
	return kinds
}

type verificationStep struct {
	invocation domain.InvocationID
	result     domain.RunMilestoneKind
}

func verificationSteps(t *testing.T, o domain.RunObservation) []verificationStep {
	t.Helper()
	var steps []verificationStep
	for _, m := range o.Milestones {
		switch m.Kind {
		case domain.MilestoneVerificationStarted:
			steps = append(steps, verificationStep{invocation: *m.InvocationID})
		case domain.MilestoneVerificationPassed, domain.MilestoneVerificationFailed:
			at := slices.IndexFunc(steps, func(s verificationStep) bool { return s.invocation == *m.InvocationID })
			if at < 0 || steps[at].result != "" {
				t.Fatalf("%s on %s has no open start: %v", m.Kind, *m.InvocationID, milestoneKinds(o))
			}
			steps[at].result = m.Kind
		case domain.MilestoneRunSubmitted, domain.MilestoneInvocationAdmitted,
			domain.MilestoneInvocationStarted, domain.MilestoneExecutionExportRecorded,
			domain.MilestoneExecutionOutcomeRecorded, domain.MilestoneTerminalRecorded,
			domain.MilestonePublicationReady, domain.MilestonePublicationBlocked,
			domain.MilestoneWorkUnitCompleted:
		}
	}
	return steps
}

func assertVerificationResults(
	t *testing.T, st *store.Store, runID domain.RunID, want ...domain.RunMilestoneKind,
) []verificationStep {
	t.Helper()
	steps := verificationSteps(t, observeProductionRun(t, st, runID))
	results := make([]domain.RunMilestoneKind, 0, len(steps))
	seen := map[domain.InvocationID]bool{}
	for _, step := range steps {
		if seen[step.invocation] {
			t.Fatalf("verification steps = %+v, want results %v on distinct invocations", steps, want)
		}
		seen[step.invocation] = true
		results = append(results, step.result)
	}
	if !slices.Equal(results, want) {
		t.Fatalf("verification steps = %+v, want results %v", steps, want)
	}
	return steps
}

func TestPublicationEnvironmentHoldCoversLockSetup(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	workDir := filepath.Join(p.workDir, "production-publication")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(workDir, "task-locks")
	if err := os.WriteFile(lockDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := p.reconcileLanes()
	if err != nil || result != (engine.ReconcileResult{}) {
		t.Fatalf("unpreparable lock directory reconcile = %#v, %v", result, err)
	}
	observation := observeProductionRun(t, p.store, p.runID)
	if observation.Hold == nil || observation.Hold.Reason != domain.HoldPublicationEnvironment {
		t.Fatalf("lock setup hold = %+v, want %s",
			observation.Hold, domain.HoldPublicationEnvironment)
	}
	if err := os.Remove(lockDir); err != nil {
		t.Fatal(err)
	}
	p.now = p.now.Add(time.Minute)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatalf("recover publication after lock setup failure: %v", err)
	}
	p.assertReady(t)
	if observation := observeProductionRun(t, p.store, p.runID); observation.Hold != nil {
		t.Errorf("repaired publication left the hold standing: %+v", observation.Hold)
	}
}

type malformedInspectionDriver struct {
	exec.StageDriver
}

func (malformedInspectionDriver) SimulatesWard() {}

func (d malformedInspectionDriver) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{Status: exec.StatusGone, Live: true}, nil
}

func TestMalformedInspectionFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)
	spec, policy, resolved := registerSubmissionArtifacts(t, f.store, "run-prod-observe-malformed")
	submitted, err := engine.SubmitProductionRun(ctx, f.store, engine.ProductionRunSpec{
		RunID: "run-prod-observe-malformed", ProjectID: "proj-prod",
		SpecArtifactID: spec.ID, PolicyArtifactID: policy.ID,
		ResolvedPolicy: resolved, Publication: productionPublicationMetadata(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.driver.Script(submitted.InvocationID, fake.StageScript{
		RunningInspects: 8, Outcome: fake.OutcomeComplete,
		Result: exec.StageResult{Summary: "never reaches acceptance"},
	})
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("dispatch reconcile: %v", err)
	}

	lying, err := engine.New(f.store, f.signet,
		malformedInspectionDriver{StageDriver: f.driver},
		unattendedProductionOptions(t)...,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lying.Reconcile(ctx); !errors.Is(err, exec.ErrInvalidStatus) {
		t.Fatalf("malformed inspection reconcile = %v, want %v", err, exec.ErrInvalidStatus)
	}
	observation := observeProductionRun(t, f.store, submitted.Run.ID)
	for _, obs := range observation.Invocations {
		if obs.Status == domain.ObservedStatusGone {
			t.Errorf("malformed inspection was projected: %+v", obs)
		}
	}
}

func TestForgedMilestonesDriveNoWorkflowDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	spec, policy, resolved := registerSubmissionArtifacts(t, f.store, "run-prod-observe-forged")
	submitted, err := engine.SubmitProductionRun(ctx, f.store, engine.ProductionRunSpec{
		RunID: "run-prod-observe-forged", ProjectID: "proj-prod",
		SpecArtifactID: spec.ID, PolicyArtifactID: policy.ID,
		ResolvedPolicy: resolved, Publication: productionPublicationMetadata(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.driver.Script(submitted.InvocationID, fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result:  exec.StageResult{Summary: "the real outcome"},
	})

	invocation := submitted.InvocationID
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, kind := range []domain.RunMilestoneKind{
			domain.MilestoneInvocationAdmitted,
			domain.MilestoneInvocationStarted,
			domain.MilestoneExecutionExportRecorded,
			domain.MilestonePublicationReady,
		} {
			if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: submitted.Run.ID, Kind: kind,
				InvocationID: &invocation,
				RecordedAt:   time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		return tx.RecordInvocationObservation(ctx, domain.InvocationObservation{
			InvocationID: submitted.InvocationID, RunID: "run-someone-else",
			Status: domain.ObservedStatusRunning, Live: true,
			ObservedAt: time.Now().UTC(),
		})
	}); err != nil {
		t.Fatalf("forge observation rows: %v", err)
	}

	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("dispatch reconcile: %v", err)
	}
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("terminal reconcile: %v", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetExecutionExport(ctx, submitted.InvocationID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("forged export milestone conjured an export read: %v", err)
		}
		if _, err := tx.GetAttentionItem(ctx,
			domain.ItemID("production-ready-"+string(submitted.Run.ID))); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("forged ready milestone conjured a ready item: %v", err)
		}
		item, err := tx.GetAttentionItem(ctx,
			domain.ItemID("execution-failure-"+string(submitted.InvocationID)))
		if err != nil {
			return err
		}
		if item.Type != domain.AttentionExecutionFailure {
			t.Errorf("real failure item = %q", item.Type)
		}
		observation, err := tx.ObserveRun(ctx, submitted.Run.ID)
		if err != nil {
			return err
		}
		if len(observation.Invocations) != 1 ||
			observation.Invocations[0].RunID != submitted.Run.ID {
			t.Errorf("forged binding was not repaired: %+v", observation.Invocations)
		}
		return nil
	}); err != nil {
		t.Fatalf("read real outcome: %v", err)
	}
}

func TestHeldWorkNoticeReachesTheOperatorThroughSignet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: deviceA, DisplayName: string(deviceA), Status: domain.DeviceActive,
			PairedAt: time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC),
			Scope:    domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	spec, policy, resolved := registerSubmissionArtifacts(t, f.store, "run-prod-held-notice")
	submitted, err := engine.SubmitProductionRun(ctx, f.store, engine.ProductionRunSpec{
		RunID: "run-prod-held-notice", ProjectID: "proj-prod",
		SpecArtifactID: spec.ID, PolicyArtifactID: policy.ID,
		ResolvedPolicy: resolved, Publication: productionPublicationMetadata(),
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	f.driver.Script(submitted.InvocationID, fake.StageScript{
		Outcome: fake.OutcomeComplete, RunningInspects: 1,
		Result: exec.StageResult{Summary: "completed after the profile was revised"},
	})
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("dispatch reconcile: %v", err)
	}
	reviseWaivedTrustProfile(t, f.store)
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("refused reconcile: %v", err)
	}
	heldWorkNotices := func() []signet.AttentionItemSnapshot {
		t.Helper()
		items, err := f.signet.ListAttentionItems(ctx)
		if err != nil {
			t.Fatalf("list attention items: %v", err)
		}
		var notices []signet.AttentionItemSnapshot
		for _, item := range items {
			if item.Item.HealthDiagnostic != nil && item.Item.HealthDiagnostic.Code == "work_held" {
				notices = append(notices, item)
			}
		}
		return notices
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		hold, found, err := tx.GetRunHold(ctx, submitted.Run.ID)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("refused run has no hold")
		}
		first := hold.FirstObservedAt.Add(-time.Hour)
		hold.FirstObservedAt, hold.LastObservedAt = first, first
		if err := tx.ClearRunHold(ctx, submitted.Run.ID); err != nil {
			return err
		}
		return tx.RecordRunHold(ctx, hold)
	}); err != nil {
		t.Fatalf("age the hold: %v", err)
	}
	restarted, err := engine.New(f.store, f.signet, f.driver, unattendedProductionOptions(t)...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	notices := heldWorkNotices()
	if len(notices) != 1 {
		t.Fatalf("held-work notices through signet = %d, want 1", len(notices))
	}
	notice := notices[0]
	if notice.Item.Status != domain.StatusOpen || notice.Item.Subject.Type != domain.SubjectTask ||
		notice.Item.Subject.ID != domain.SubjectID(submitted.Run.TaskID) ||
		!strings.Contains(notice.Item.Reason, string(submitted.Run.ID)) ||
		!strings.Contains(notice.Item.Reason, string(domain.HoldAdmissionPolicyRefused)) {
		t.Fatalf("held-work notice = %+v", notice.Item)
	}
}

type stoppingBackend struct {
	fake.RunnerBackend
	armed *atomic.Bool
	block func()
}

func (b stoppingBackend) Capabilities() exec.CapabilitySet {
	if b.armed.CompareAndSwap(true, false) {
		b.block()
	}
	return b.RunnerBackend.Capabilities()
}

func TestRunObservationShowsInTransactionBlockOnEveryLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var (
		env   engine.AdmissionEnvironment
		armed atomic.Bool
		f     *workflowFixture
	)
	f = openUnattendedFixtureWith(t, t.TempDir(), true, testIdentity, testPoolLimit,
		func(e *engine.AdmissionEnvironment) { env = *e },
		func(*store.Store, *signet.BlobStore) []engine.Option {
			backend := stoppingBackend{
				RunnerBackend: fake.RunnerBackend{
					BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff),
					Caps:        exec.NewCapabilitySet(conformantCeiling(t)...),
				},
				armed: &armed,
				block: func() { blockUnattendedOperation(t, f, "block-mid-dispatch") },
			}
			return []engine.Option{engine.WithSimulatedWard(), engine.WithAdmission(backend,
				[]exec.Capability{exec.CapPostExitExport}, env, func() time.Time { return admittedAt })}
		})
	f.seed(t)
	f.approve(t)
	feedback := f.openFeedback(t)
	invocationID := f.discuss(t, feedback)
	f.scriptCompletion(invocationID, fake.OutcomeComplete)

	armed.Store(true)
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("blocked dispatch stopped the reconcile loop: %v", err)
	}
	if armed.Load() {
		t.Fatal("dispatch never probed the backend: the block did not land mid-dispatch")
	}
	observation := observeProductionRun(t, f.store, testRunID)
	if observation.Hold == nil {
		t.Fatal("run blocked inside the admitting transaction shows no hold")
	}
	if observation.Hold.Reason != domain.HoldBlockingSystemHealth {
		t.Errorf("hold reason = %s, want %s", observation.Hold.Reason, domain.HoldBlockingSystemHealth)
	}
	if observation.Hold.InvocationID == nil || *observation.Hold.InvocationID != invocationID {
		t.Errorf("hold invocation = %v, want %s", observation.Hold.InvocationID, invocationID)
	}
}

func blockUnattendedOperation(t *testing.T, f *workflowFixture, id string) {
	t.Helper()
	posture := domain.HealthPostureBlocking
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ItemID("health-" + id), ProjectID: "proj-235",
		Subject:           domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:              domain.AttentionSystemHealth,
		Priority:          domain.PriorityNormal,
		Reason:            "blocking health committed mid-dispatch",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Posture:           &posture,
		Status:            domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	if err := f.signet.PutItem(context.Background(), item); err != nil {
		t.Fatalf("open blocking item: %v", err)
	}
}
