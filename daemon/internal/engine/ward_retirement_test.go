package engine

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestOnlyADriverThatSimulatesTheWardMayAdmitIt(t *testing.T) {
	t.Parallel()
	fake := execfake.NewStageDriver()
	if err := WithSimulatedWard()(&Engine{driver: struct{ exec.StageDriver }{fake}}); err == nil {
		t.Fatal("a driver without the simulator marker may admit the ward")
	}
	e := &Engine{driver: fake}
	if err := WithSimulatedWard()(e); err != nil || !e.simulatesWard {
		t.Fatalf("the scenario driver simulates the ward = %t, %v", e.simulatesWard, err)
	}
}

func TestReviewsSimulateTheWardOnlyWhenTheEngineDoes(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 1)
	compose := func(e *Engine) error {
		e.productionPublication = &productionPublicationWorkflow{holdOnly: true}
		return nil
	}
	for simulated, options := range map[bool][]Option{
		false: {compose},
		true:  {compose, WithSimulatedWard()},
	} {
		e, err := New(f.store, f.signet, f.newDriver(t), options...)
		if err != nil {
			t.Fatal(err)
		}
		if e.productionPublication.simulatesWard != simulated {
			t.Errorf("engine simulates the ward = %t, its reviews = %t", simulated, !simulated)
		}
	}
}

func (c cordonedImplementer) storedAdmission(t *testing.T) domain.ExecutionAdmission {
	t.Helper()
	var admission domain.ExecutionAdmission
	if err := c.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		if admission, err = tx.GetExecutionAdmissionRecord(t.Context(), c.id); err != nil {
			return err
		}
		superseded, err := tx.ListSupersededExecutionAdmissions(t.Context(), c.id)
		if err == nil && len(superseded) != 0 {
			t.Errorf("%d admissions superseded, want none", len(superseded))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admission
}

func requireDispatchUnreserved(t *testing.T, st *store.Store, id domain.InvocationID) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		free, err := tx.TryMarkOutboxDispatching(t.Context(), string(id))
		if err != nil {
			return err
		}
		if !free {
			t.Error("the refused launch still holds its dispatch reservation")
		}
		return tx.ReleaseOutboxDispatch(t.Context(), string(id))
	}); err != nil {
		t.Fatal(err)
	}
}

func reserveDispatch(t *testing.T, st *store.Store, id domain.InvocationID) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		reserved, err := tx.TryMarkOutboxDispatching(t.Context(), string(id))
		if err == nil && !reserved {
			t.Error("the launch could not be reserved")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAWardAdmissionStoredBeforeRetirementNeverStarts(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]*domain.ExecutionMode{
		"still set to ward":    new(domain.ExecutionModeWard),
		"set back to cordoned": new(domain.ExecutionModeCordoned),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			c := newCordonedImplementer(t)
			c.moveToWard(t)
			c.engine.driver = &failFirstStart{StageDriver: c.engine.driver}
			if _, err := c.engine.Reconcile(ctx); err == nil {
				t.Fatal("the injected start failure did not surface")
			}
			stored := c.storedAdmission(t)
			if stored.Backend != string(domain.BackendFreshVMReadOnlyVolumeHandoff) {
				t.Fatalf("the stored admission is placed on %s, want the ward", stored.Backend)
			}

			c.engine.simulatesWard = false
			setExecutionMode(c.engine, mode)
			for _, stoppedWhileReserved := range []bool{false, true} {
				if stoppedWhileReserved {
					reserveDispatch(t, c.store, c.id)
				}
				if started, err := c.engine.dispatchPendingInvocations(ctx); err != nil || started != 0 {
					t.Fatalf("dispatch = %d, %v; want the launch refused", started, err)
				}
				if _, started := c.driver.StartSpec(c.id); started {
					t.Fatal("the stored ward admission started")
				}
				if hold := storedRunHold(t, c.store, c.runID); hold == nil || hold.Reason != domain.HoldAdmissionPolicyRefused {
					t.Fatalf("hold = %+v, want %s", hold, domain.HoldAdmissionPolicyRefused)
				}
				if got := c.storedAdmission(t); !reflect.DeepEqual(got, stored) {
					t.Fatalf("the refused admission became %+v, want %+v", got, stored)
				}
				requireDispatchUnreserved(t, c.store, c.id)
			}
		})
	}
}

type stopAfterFirstStart struct {
	exec.StageDriver
	stopped bool
}

func (d *stopAfterFirstStart) Start(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if err := d.StageDriver.Start(ctx, id, spec); err != nil || d.stopped {
		return err
	}
	d.stopped = true
	return errors.New("injected stop before the start was recorded")
}

func TestAWardAttemptStartedBeforeRetirementIsStillCollected(t *testing.T) {
	t.Parallel()
	for name, startRecorded := range map[string]bool{
		"start recorded":                     true,
		"stopped before recording the start": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			c := newCordonedImplementer(t)
			c.driver.Script(c.id, execfake.StageScript{RunningInspects: 1, Outcome: execfake.OutcomeFail})
			c.moveToWard(t)
			if !startRecorded {
				c.engine.driver = &stopAfterFirstStart{StageDriver: c.engine.driver}
			}
			if _, err := c.engine.Reconcile(ctx); (err == nil) != startRecorded {
				t.Fatalf("first pass = %v, want an error only when the start went unrecorded", err)
			}
			spec, started := c.driver.StartSpec(c.id)
			if !started || spec.BackendClass != domain.BackendFreshVMReadOnlyVolumeHandoff {
				t.Fatalf("started %t on %s, want the ward", started, spec.BackendClass)
			}

			c.engine.simulatesWard = false
			if _, err := c.engine.dispatchPendingInvocations(ctx); err != nil {
				t.Fatal(err)
			}
			if hold := storedRunHold(t, c.store, c.runID); hold != nil {
				t.Fatalf("the started ward attempt is held: %+v", hold)
			}
			for range 3 {
				if _, err := c.engine.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
				_, err := tx.GetAttentionItem(ctx, domain.ItemID("execution-failure-"+string(c.id)))
				return err
			}); err != nil {
				t.Fatalf("the ended ward attempt raised no failure card: %v", err)
			}
		})
	}
}

func TestARetiredWardTaskLeavesACordonedTaskRunning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, true, 2)
	driver := f.newDriver(t)
	engine := f.newEngine(t, driver)
	engine.simulatesWard = false
	setExecutionMode(engine, nil)
	composeProvenDaemonCordon(t, f.store, engine)
	const warded, cordoned = domain.RunID("warded-run"), domain.RunID("cordoned-run")
	body := []byte("Investigate another work item.")
	other := testSpecificationArtifact(t, "other-work-item", domain.ArtifactKindSpecification,
		domain.Digest(contentaddr.Sum(body)), domain.ProducerAgent, "work-item-importer")
	if _, err := f.blobs.Put(other.Digest, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, other) }); err != nil {
		t.Fatal(err)
	}
	for runID, spec := range map[domain.RunID]domain.ArtifactID{warded: f.source.ID, cordoned: other.ID} {
		policy, err := domain.NewResolvedPolicy(runID, f.policy.Keys)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SubmitProductionRun(ctx, f.store, ProductionRunSpec{
			RunID: runID, ProjectID: "project-1",
			SpecArtifactID: spec, PolicyArtifactID: f.policyArt.ID, ResolvedPolicy: policy,
			Publication: ProductionPublication{
				Title: "Implement the work item", Body: "Implements the submitted specification.",
				CommitAuthor: ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
			},
		}); err != nil {
			t.Fatal(err)
		}
		driver.Script(productionInvocationID(runID), execfake.StageScript{RunningInspects: 10, Outcome: execfake.OutcomeFail})
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		run, err := tx.GetRun(ctx, warded)
		if err != nil {
			return err
		}
		return tx.SetTaskExecutionMode(ctx, domain.TaskExecutionMode{
			TaskID: run.TaskID, Mode: domain.ExecutionModeWard, SetBy: "cli:operator", SetAt: *f.now,
		})
	}); err != nil {
		t.Fatal(err)
	}

	if started, err := engine.dispatchPendingInvocations(ctx); err != nil || started != 1 {
		t.Fatalf("dispatch = %d, %v; want the cordoned task alone", started, err)
	}
	spec, started := driver.StartSpec(productionInvocationID(cordoned))
	if !started || spec.BackendClass != domain.BackendCordonedHostProcess {
		t.Fatalf("the cordoned task started %t on %q", started, spec.BackendClass)
	}
	refused := productionInvocationID(warded)
	if _, started := driver.StartSpec(refused); started {
		t.Fatal("the warded task started")
	}
	if hold := storedRunHold(t, f.store, warded); hold == nil || hold.Reason != domain.HoldAdmissionPolicyRefused {
		t.Fatalf("hold = %+v, want %s", hold, domain.HoldAdmissionPolicyRefused)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetExecutionAdmissionRecord(ctx, refused); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the refused task's admission read = %v, want none", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireDispatchUnreserved(t, f.store, refused)
}

type inspectedReviews struct {
	exec.ReviewSource
	status exec.Status
	err    error
}

func (s inspectedReviews) Inspect(context.Context, domain.InvocationID) (exec.Status, error) {
	return s.status, s.err
}

func TestAWardReviewStoredBeforeRetirementNeverStarts(t *testing.T) {
	t.Parallel()
	for role, id := range map[domain.RoleName]domain.InvocationID{
		domain.RoleReviewer:       ProductionReviewInvocationID("run-stored-ward-review", 1),
		domain.RoleShadowReviewer: ProductionShadowReviewInvocationID("run-stored-ward-review", 1),
	} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const runID = domain.RunID("run-stored-ward-review")
			g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeWard))
			g.putRun(t, runID)
			g.w.simulatesWard = true
			stored, err := g.w.ensureReviewAdmission(ctx, role, runID, id)
			if err != nil || stored.Class() != domain.BackendFreshVMReadOnlyVolumeHandoff {
				t.Fatalf("stored review = %+v, %v; want a ward one", stored, err)
			}
			g.w.simulatesWard = false
			g.w.projectAuthority = FixedProjectAuthority(cordonedProject(true, domain.ExecutionModeCordoned))
			inspect := func(source inspectedReviews) error {
				g.w.reviewSource, g.w.shadowReviewSource = source, inspectedReviews{err: errors.New("the other role's source")}
				if role == domain.RoleShadowReviewer {
					g.w.reviewSource, g.w.shadowReviewSource = g.w.shadowReviewSource, g.w.reviewSource
				}
				got, err := g.w.ensureReviewAdmission(ctx, role, runID, id)
				if !reflect.DeepEqual(got, stored) {
					t.Fatalf("the stored review became %+v, want %+v", got, stored)
				}
				return err
			}

			if err := inspect(inspectedReviews{status: exec.StatusRunning}); err != nil {
				t.Fatalf("a running ward review = %v, want it followed to its end", err)
			}
			if held := reviewLaunchesHeld(t, g.store); held != 1 {
				t.Fatalf("a running ward review holds %d slots, want its own", held)
			}
			for _, unstarted := range []error{
				exec.ErrUnknownInvocation,
				&exec.ReviewSourceFailure{Class: domain.ReviewFailureConfiguration, Err: domain.ErrWardRetired},
			} {
				if err := inspect(inspectedReviews{err: unstarted}); !errors.Is(err, domain.ErrWardRetired) || !reviewLaunchRefusal(err) {
					t.Fatalf("after %v the stored review = %v, want it refused", unstarted, err)
				}
			}
		})
	}
}

func reviewLaunchesHeld(t *testing.T, st *store.Store) int {
	t.Helper()
	var held int
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		held, err = tx.ReviewLaunchesHeld(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAWardReviewRefusedAfterItsAdmissionHoldsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const runID = domain.RunID("run-refused-ward-review")
	g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeWard))
	g.putRun(t, runID)
	id := ProductionReviewInvocationID(runID, 1)
	g.w.simulatesWard = true
	if _, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id); err != nil {
		t.Fatal(err)
	}
	waiting := domain.LaunchReservation{
		InvocationID: "inv-waiting", RunID: runID, Kind: domain.ReservationVerification, MemoryMiB: 4096,
	}
	reserve := func() error {
		return g.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RequireMachineCapacity(ctx, 4096, waiting, cordonedReviewAt)
		})
	}
	if err := reserve(); !errors.Is(err, domain.ErrMachineCapacity) {
		t.Fatalf("launch beside the admitted review = %v, want it to wait for memory", err)
	}

	g.w.simulatesWard = false
	g.w.reviewSource = inspectedReviews{err: exec.ErrUnknownInvocation}
	for range 2 {
		if _, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id); !errors.Is(err, domain.ErrWardRetired) {
			t.Fatalf("stored ward review = %v, want it refused", err)
		}
	}
	if held := reviewLaunchesHeld(t, g.store); held != 0 {
		t.Fatalf("the refused review holds %d slots, want none", held)
	}
	if err := reserve(); err != nil {
		t.Fatalf("launch after the refusal = %v, want the review's memory free", err)
	}
}

func TestAWardReviewWithNoProjectImageNamesTheRetirement(t *testing.T) {
	t.Parallel()
	project := cordonedProject(true, domain.ExecutionModeWard)
	project.RecipeBinding = &domain.RecipeBinding{}
	g := newCordonedReviewGate(t, project)
	const runID = domain.RunID("run-ward-review-no-image")
	g.putRun(t, runID)
	_, err := g.w.ensureReviewAdmission(t.Context(), domain.RoleReviewer, runID, ProductionReviewInvocationID(runID, 1))
	if !errors.Is(err, domain.ErrWardModeWithoutProjectImage) || !errors.Is(err, domain.ErrWardRetired) || !reviewLaunchRefusal(err) {
		t.Fatalf("review = %v, want ErrWardRetired over ErrWardModeWithoutProjectImage as a launch refusal", err)
	}
}

func TestAReviewWithNoProjectAuthorityIsRefusedAsAWardLaunch(t *testing.T) {
	t.Parallel()
	g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeCordoned))
	g.w.projectAuthority = nil
	const runID = domain.RunID("run-default-ward-review")
	g.putRun(t, runID)
	id := ProductionReviewInvocationID(runID, 1)
	if _, err := g.w.ensureReviewAdmission(t.Context(), domain.RoleReviewer, runID, id); !errors.Is(err, domain.ErrWardRetired) {
		t.Fatalf("review on the old default = %v, want ErrWardRetired", err)
	}
	if _, found, err := g.w.storedReviewAdmission(t.Context(), domain.RoleReviewer, runID, id); err != nil || found {
		t.Fatalf("the refused review's admission was stored = %t, %v", found, err)
	}
}

type abortedReviews struct {
	exec.ReviewSource
	aborted []domain.InvocationID
}

func (s *abortedReviews) VerifyRequestAuthority(_ context.Context, id domain.InvocationID, _ domain.Digest) error {
	s.aborted = append(s.aborted, id)
	return domain.ErrParentKeyMismatch
}

func TestARetiredShadowReviewIsAbandonedWithAnAdvisory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeWard))
	abandoned := 0
	g.w.shadowReviewFailure = func(domain.RunID, int, domain.ReviewFailureClass, error) { abandoned++ }
	source := &abortedReviews{}
	g.w.shadowReviewSource = source
	const runID = domain.RunID("run-shadow-retired")
	g.putRun(t, runID)
	id := ProductionShadowReviewInvocationID(runID, 1)
	_, err := g.w.ensureReviewAdmission(ctx, domain.RoleShadowReviewer, runID, id)
	complete, err := g.w.refuseShadowReviewAdmission(ctx,
		productionPublicationTask{RunID: runID, ProjectID: "project-shadow"},
		domain.ReviewRecord{RunID: runID, Round: 1, CompletedAt: cordonedReviewAt.Add(-time.Minute)}, id, err)
	if err != nil || !complete || abandoned != 1 {
		t.Fatalf("retired shadow = complete %t, abandoned %d, %v", complete, abandoned, err)
	}
	if !slices.Equal(source.aborted, []domain.InvocationID{id}) {
		t.Fatalf("aborted requests = %v, want the retired shadow's", source.aborted)
	}
	if err := g.store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, shadowReviewRefusedItemID(id))
		if err == nil && !strings.Contains(item.Reason, "the ward, which is retired") {
			t.Errorf("advisory reason = %q, want it to name the retirement", item.Reason)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, g.store, runID); hold != nil {
		t.Fatalf("hold = %+v, want the routed review free to go on", hold)
	}
}
