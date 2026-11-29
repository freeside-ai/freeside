package daemoncompose

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// The tests in this file compose the daemon's parts with the functions Start
// calls and drive what those functions return, so each pins the wiring
// between two parts that their own package tests fake (#3797). Start itself
// needs a container runtime, an agent tree, the App authority, and GitHub,
// and runs in no test, so the fixtures stand in for these lines and nothing
// here fails when one of them goes: the gate in Start's ControlRouteInputs,
// ComposeClaudeWorkflow's late.ClaudeWiring assignment and its newClaudeEngine
// call, and the readiness set composeClaudeDriver builds.

const (
	// wiringProject is reentryReadyItem's project, so every way work starts
	// is for one project on one store.
	wiringProject    = domain.ProjectID("project-1")
	wiringDevice     = domain.DeviceID("device-wiring")
	wiringIssue      = 7
	wiringEngineRun  = domain.RunID("run-wiring-engine")
	wiringReentryRun = domain.RunID("run-wiring-reentry")
)

// wiringFixture is the composed daemon around one project's real readiness
// evaluator.
type wiringFixture struct {
	t         *testing.T
	store     *store.Store
	readiness *readinessFixture
	evaluator *projectReadinessEvaluator
	late      *StartupBindings
	attention *signet.Service
	loops     *ClaudeLoops
	engine    *engine.Engine
	driver    *execfake.StageDriver
	initiator IntakeInitiator
	readyItem domain.AttentionItem
}

// newWiringFixture composes the parts in Start's order: the attention
// service before the Claude composition is bound to late, then the engine,
// then the loops.
func newWiringFixture(t *testing.T) *wiringFixture {
	t.Helper()
	intake := newIntakeFixture(t)
	f := &wiringFixture{
		t: t, store: intake.store, late: &StartupBindings{},
		readiness: readinessFixtureOn(t, intake.store),
		initiator: intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5),
		readyItem: reentryReadyItem(t, intake.store, wiringReentryRun),
	}
	// A project is bound to one repository, so intake reads the ready item's.
	f.initiator.ProjectID, f.initiator.Repo, f.initiator.RepositoryID = wiringProject, testTipWatch.Repo, tipWatchRepositoryID
	f.readiness.authority.ProjectID = wiringProject
	f.evaluator = f.readiness.evaluator(nil)
	if readiness := f.readiness.evaluate(f.evaluator); !readiness.Ready() {
		t.Fatalf("fresh project not ready: %+v", readiness.NotPassed())
	}

	var doctorAvailable atomic.Bool
	manual := engine.ManualInitiator{PolicyKeys: f.initiator.PolicyKeys, CommitAuthor: f.initiator.CommitAuthor}
	f.attention = newAttentionService(f.store, intake.blobs, StartOptions{Now: func() time.Time { return intake.now }},
		nil, "wiring-test", domain.ConnectionLoopback, nil,
		func(project domain.ProjectID) (engine.ManualInitiator, bool) { return manual, project == wiringProject },
		nil, 0, &doctorAvailable, f.late, engine.NewRunningWork())
	wiring := &ClaudeComposition{
		readiness: &projectReadinessSet{evaluators: []*projectReadinessEvaluator{f.evaluator}},
		janitor:   &janitorSession{janitor: &stubJanitorRunner{}},
		observePull: func(context.Context, string, int) (publish.PullObservation, error) {
			observed := exactPull("open", false)
			observed.HeadSHA = reentryTestNewHead
			return observed, nil
		},
		observeIssue: func(_ context.Context, _ string, number int) (publish.IssueObservation, error) {
			return publish.IssueObservation{Number: number, State: "open"}, nil
		},
		observeLabelIssues: func(context.Context, string, string) (publish.LabelIssuesObservation, error) {
			return publish.LabelIssuesObservation{Issues: labeledOpen(wiringIssue), RepositoryID: tipWatchRepositoryID}, nil
		},
	}
	f.late.ClaudeWiring = wiring

	var err error
	f.driver = execfake.NewStageDriver()
	if f.engine, err = newClaudeEngine(f.store, f.attention, f.driver, wiring); err != nil {
		t.Fatal(err)
	}
	// The loops get an engine with no gate, so only the intake loop's own
	// gate can refuse an occurrence.
	noop := func(context.Context) error { return nil }
	f.loops, err = ComposeClaudeLoops(t.Context(), f.store, f.attention, intake.blobs, ClaudeStartupConfig{
		Claude:           &ClaudeDriverConfig{OperatingMode: domain.ModeAttendedDev},
		DoctorInterval:   time.Hour,
		IntakeInitiators: []IntakeInitiator{f.initiator},
	}, wiring, intake.engine, nil, noop, noop, f.late, &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}

	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: wiringDevice, DisplayName: "Mac", Status: domain.DeviceActive, PairedAt: intake.now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// queueEngineRun starts a fake run and walks it to a queued invocation, the
// next engine pass's first start. Its cards are approved and answered while
// the gate refuses or passes alike: only the start itself is gated.
func (f *wiringFixture) queueEngineRun(t *testing.T) {
	t.Helper()
	run, err := f.engine.StartFakeRun(t.Context(), engine.FakeRunSpec{
		RunID: wiringEngineRun, ProjectID: wiringProject,
		SpecDigest:   domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PolicyDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.decide(t, "approval-"+run.ID, "cmd-approve", domain.ActionApprove, "")
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.driver.Script("inv-cmd-discuss", execfake.StageScript{RunningInspects: 100, Outcome: execfake.OutcomeComplete})
	f.decide(t, "feedback-"+run.ID, "cmd-discuss", domain.ActionDiscuss, "proceed with stage work")
}

func (f *wiringFixture) decide(t *testing.T, card domain.RunID, commandID string, action domain.Action, message string) {
	t.Helper()
	snap, err := f.attention.GetAttentionItem(t.Context(), domain.ItemID(card))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: wiringDevice, ExpectedEntityVersion: snap.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: snap.Item.ID, ItemVersion: snap.Item.ItemVersion, Action: action, Message: message,
		},
	}); err != nil {
		t.Fatal(err)
	}
}

// engineStarted runs one engine pass and reports whether the queued run's
// invocation reached the driver.
func (f *wiringFixture) engineStarted(t *testing.T) bool {
	t.Helper()
	if _, err := f.engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, started := f.driver.StartSpec("inv-cmd-discuss")
	return started
}

func (f *wiringFixture) submit(t *testing.T, commandID string) error {
	t.Helper()
	_, err := f.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: wiringDevice, Kind: domain.CommandKindSubmitTask,
		SubmitTask: signet.SubmitTaskPayload{ProjectID: wiringProject, Source: "New work"},
	})
	return err
}

// submitted reports whether commandID's submission was recorded.
func (f *wiringFixture) submitted(t *testing.T, commandID string) bool {
	t.Helper()
	err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetTaskSubmission(t.Context(), commandID)
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// controlGate runs the late-bound gate, which is the one Start gives the
// control routes. The routes themselves are tested in cmd/freesided.
func (f *wiringFixture) controlGate(t *testing.T) error {
	t.Helper()
	return f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		return f.late.ProjectReadinessGate(t.Context(), tx, wiringProject)
	})
}

func (f *wiringFixture) intake(t *testing.T) error {
	t.Helper()
	return f.loops.IntakeReconcilerLoop.reconcilePresent(t.Context(), f.initiator, wiringIssue)
}

// admitted reports whether the labeled issue's occurrence was admitted.
func (f *wiringFixture) admitted(t *testing.T) bool {
	t.Helper()
	var admitted bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		occurrence, _, err := tx.LatestIntakeOccurrence(t.Context(), tipWatchRepositoryID, wiringIssue, f.initiator.Label)
		admitted = occurrence.Admission != nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admitted
}

// TestComposedDaemonAppliesTheReadinessGateWhereWorkStarts: through the
// functions Start composes the daemon with, a project whose readiness breaks
// in the store is refused new work at each way work starts, and takes it once
// readiness is repaired. The engine, intake, and reconciler assertions each
// fail alone when their own wiring drops the gate; client submission and the
// control routes share the late-bound gate and fail together (#3797). The
// reconciler's re-entries share one gate field, so one of them stands for
// all four.
func TestComposedDaemonAppliesTheReadinessGateWhereWorkStarts(t *testing.T) {
	t.Parallel()
	f := newWiringFixture(t)
	f.queueEngineRun(t)

	f.readiness.trust(readinessReviewDigest, selectorRepositoryID+1, "broken/**")
	f.readiness.refresh(f.evaluator)
	// Each check reports with Error, so one lost wiring hides no other.
	if f.engineStarted(t) {
		t.Error("the engine started a run while the project was not ready")
	}
	if err := f.submit(t, "cmd-broken"); !errors.Is(err, domain.ErrProjectNotReady) || f.submitted(t, "cmd-broken") {
		t.Errorf("client submission while not ready = %v, want ErrProjectNotReady and no record", err)
	}
	if err := f.controlGate(t); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Errorf("control routes' gate while not ready = %v, want ErrProjectNotReady", err)
	}
	if err := f.intake(t); !errors.Is(err, domain.ErrProjectNotReady) || f.admitted(t) {
		t.Errorf("label intake while not ready = %v, want ErrProjectNotReady and no admission", err)
	}
	if failures, err := reconcileActiveResource(f.loops.ActiveReconciler, t.Context()); err != nil ||
		len(failures) != 1 || !errors.Is(failures[0], domain.ErrProjectNotReady) {
		t.Errorf("reconciler re-entry while not ready = %v, %v; want one ErrProjectNotReady failure", failures, err)
	}
	if t.Failed() {
		return
	}
	assertNoReentry(t, f.store, wiringReentryRun)

	f.readiness.trust(readinessReviewDigest, selectorRepositoryID, "repaired/**")
	f.readiness.refresh(f.evaluator)
	// The engine goes first: its pass would also pick up the work the other
	// paths are about to start.
	if !f.engineStarted(t) {
		t.Error("the engine did not start the held run once the project was ready")
	}
	if err := f.submit(t, "cmd-repaired"); err != nil || !f.submitted(t, "cmd-repaired") {
		t.Errorf("client submission once ready = %v, want accepted and recorded", err)
	}
	if err := f.controlGate(t); err != nil {
		t.Errorf("control routes' gate once ready = %v", err)
	}
	if err := f.intake(t); err != nil || !f.admitted(t) {
		t.Errorf("label intake once ready = %v, want the occurrence admitted", err)
	}
	if failures, err := reconcileActiveResource(f.loops.ActiveReconciler, t.Context()); err != nil || len(failures) != 0 {
		t.Errorf("reconciler re-entry once ready = %v, %v", failures, err)
	}
	assertReentryStarted(t, f.store, f.readyItem,
		domain.ReadinessInvalidationHeadChanged, reentryTestBase, reentryTestNewHead)
}
