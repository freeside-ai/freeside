package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// projectGate is a readiness gate that refuses the projects a test names,
// with trust_profile failed, and passes every other.
type projectGate struct {
	mu      sync.Mutex
	refused map[domain.ProjectID]bool
}

func (g *projectGate) refuse(projects ...domain.ProjectID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused = map[domain.ProjectID]bool{}
	for _, project := range projects {
		g.refused[project] = true
	}
}

func (g *projectGate) gate(ctx context.Context, tx *store.ReadTx, project domain.ProjectID) error {
	g.mu.Lock()
	refused := g.refused[project]
	g.mu.Unlock()
	if !refused {
		return nil
	}
	return notReadyGate(domain.ProjectReadinessTrustProfile)(ctx, tx, project)
}

// readinessDispatchRun is one specification run of the two-project
// fixture.
type readinessDispatchRun struct {
	run        domain.RunID
	project    domain.ProjectID
	invocation domain.InvocationID
}

var readinessDispatchRuns = []readinessDispatchRun{
	{run: "specification-run", project: "project-1", invocation: specificationInvocationID("specification-run", 1)},
	{run: "gadgets-run", project: "project-2", invocation: specificationInvocationID("gadgets-run", 1)},
}

// newReadinessDispatchEngine is an unattended engine whose admissions the
// backend proves, with a pending specification attempt in each of two
// projects and gate as its readiness gate. projects answers each project's
// settings, both on the trusted repository until a test edits one. A started
// invocation reads as running for runningInspects reads.
func newReadinessDispatchEngine(
	t *testing.T, gate *projectGate, runningInspects int,
) (f specificationFixture, engine *Engine, projects map[domain.ProjectID]ProjectAuthority) {
	t.Helper()
	f = newSpecificationFixture(t, false, 4)
	driver := f.newDriver(t)
	for _, r := range readinessDispatchRuns {
		if err := specifyfake.Script(driver, r.invocation, 0, runningInspects, specify.Output{Specification: &specify.Specification{
			Summary: "ready", Body: "# Specification\n\nImplement.", Addressals: []specify.Addressal{},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	f.submit(t)
	// A resolved policy names its run, so the second run has its own.
	policy, err := domain.NewResolvedPolicy("gadgets-run", f.policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	policyArt := testSpecificationArtifact(t, "gadgets-policy", domain.ArtifactKindPolicy,
		policy.Digest, domain.ProducerDaemon, "policy-resolver")
	policyBody, err := json.Marshal(policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.blobs.Put(policyArt.Digest, bytes.NewReader(policyBody)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutArtifact(t.Context(), policyArt)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitSpecificationRun(t.Context(), f.store, SpecificationRunSpec{
		SpecificationRunID: "gadgets-run", ImplementationRunID: "gadgets-implementation-run",
		ProjectID: "project-2", SourceArtifactID: f.source.ID, PolicyArtifactID: policyArt.ID,
		ResolvedPolicy: policy,
		Publication: ProductionPublication{
			Title: "Implement approved work item", Body: "Implements the operator-approved specification.",
			CommitAuthor: ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
		},
	}); err != nil {
		t.Fatal(err)
	}
	h := &readmissionFixture{
		selectionHoldFixture: &selectionHoldFixture{
			fixture: f, engine: f.newEngine(t, driver), selected: selectionTestImage,
		},
		configuration: "A",
	}
	h.engine.selectImage = func(
		context.Context, domain.InvocationID, domain.BaseRevision, *domain.ImageUpkeepRefusal,
	) (domain.ImageRef, error) {
		return h.selected, nil
	}
	h.backend = reconfigurableBackend{
		RunnerBackend: h.engine.admission.backend, configuration: &h.configuration, proved: &h.proved,
	}
	h.engine.admission.backend = h.backend
	h.engine.admission.environment.OperatingMode = domain.ModeUnattended
	h.engine.admission.environment.ReviewConfigurationDigest = "sha256:review-config"
	h.engine.readinessGate = gate.gate
	base := h.engine.admission.environment.Base
	warded := domain.BackendFreshVMReadOnlyVolumeHandoff
	projects = map[domain.ProjectID]ProjectAuthority{}
	for _, r := range readinessDispatchRuns {
		projects[r.project] = ProjectAuthority{
			ProjectID: r.project, Repo: base.Repo, RepositoryID: base.RepositoryID,
			BaseRef: base.BaseRef, WriterClass: &warded,
		}
	}
	h.engine.projectAuthoritySource = projectsByID(projects)
	seedUnattendedAdmissionTrust(t, f.store, base)
	h.prove(t)
	return f, h.engine, projects
}

func requireAttempt(t *testing.T, st *store.Store, r readinessDispatchRun, want bool) {
	t.Helper()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), r.run)
		if err != nil {
			return err
		}
		if got := attemptRecorded(run, r.invocation); got != want {
			t.Errorf("%s attempt recorded = %t, want %t", r.run, got, want)
		}
		if _, err := tx.GetExecutionAdmissionRecord(t.Context(), r.invocation); !want && !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s admission record err = %v, want none recorded", r.run, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestProjectNotReadyHoldsOnlyItsOwnLaunch: unattended, a project that is
// not ready holds its own new attempt under blocking_system_health and
// records no admission for it, and the other project's attempt starts in
// the same pass, whichever of the two the pass reaches first (#3212). Its
// settings name a repository no trust profile covers, whose admission
// refusal would end the pass for both projects, so the start also pins
// the gate ahead of admission's own policy checks. Once the project is
// ready and its settings repaired, the next pass starts it and clears the
// hold.
func TestProjectNotReadyHoldsOnlyItsOwnLaunch(t *testing.T) {
	t.Parallel()
	for i, refused := range readinessDispatchRuns {
		ready := readinessDispatchRuns[1-i]
		t.Run(string(refused.project), func(t *testing.T) {
			t.Parallel()
			gate := &projectGate{}
			gate.refuse(refused.project)
			f, engine, projects := newReadinessDispatchEngine(t, gate, 0)
			trusted := projects[refused.project]
			untrusted := trusted
			untrusted.Repo, untrusted.RepositoryID = "owner/untrusted", 99
			projects[refused.project] = untrusted
			started, err := engine.dispatchPendingInvocations(t.Context())
			if err != nil || started != 1 {
				t.Fatalf("dispatch = %d started, err %v; want the ready project's attempt alone", started, err)
			}
			requirePauseHold(t, f.store, refused.run, "not ready")
			if hold := storedRunHold(t, f.store, ready.run); hold != nil {
				t.Fatalf("ready project's run hold = %+v, want none", hold)
			}
			requireAttempt(t, f.store, refused, false)
			requireAttempt(t, f.store, ready, true)

			gate.refuse()
			projects[refused.project] = trusted
			if started, err := engine.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
				t.Fatalf("dispatch once ready = %d started, err %v; want 1", started, err)
			}
			if hold := storedRunHold(t, f.store, refused.run); hold != nil {
				t.Fatalf("hold after the start = %+v, want none", hold)
			}
		})
	}
}

// TestProjectNotReadyHoldsARecordedAttempt: an unattended attempt recorded
// while its project was ready and never started is held, not started, once
// the project is not ready, whether its stored admission replays or is
// admitted again under a changed configuration; the stored admission is
// kept. Once ready, the next pass starts it.
func TestProjectNotReadyHoldsARecordedAttempt(t *testing.T) {
	t.Parallel()
	for name, reconfigure := range map[string]bool{"replayed": false, "re-admitted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newReadmissionFixture(t, func(driver exec.StageDriver) exec.StageDriver {
				return &failFirstStart{StageDriver: driver}
			})
			stored := h.storedAdmission(t)
			if reconfigure {
				h.configuration = "B"
				h.prove(t)
			}
			gate := &projectGate{}
			gate.refuse("project-1")
			h.engine.readinessGate = gate.gate
			if started := h.dispatch(t); started != 0 {
				t.Fatalf("started %d for a project that is not ready", started)
			}
			h.requireHold(t, domain.HoldBlockingSystemHealth)
			if got := h.storedAdmission(t); got.ID != stored.ID {
				t.Fatalf("a held attempt replaced its stored admission with %s", got.ID)
			}
			if got := h.superseded(t); len(got) != 0 {
				t.Fatalf("a held attempt superseded %d admissions", len(got))
			}

			gate.refuse()
			if started := h.dispatch(t); started != 1 {
				t.Fatalf("started %d once ready, want 1", started)
			}
			if hold, found := h.hold(t); found {
				t.Fatalf("hold after the start = %+v, want none", hold)
			}
		})
	}
}

// TestProjectNotReadyReleasesOnlyAnUnstartedReservation: at a pool limit of
// one, an attempt recorded with its reservation standing is held when its
// project is not ready. When the driver has no record of it, the reservation
// is released and the other project's attempt starts in the same pass, even
// when the recorded admission no longer passes current policy, which would
// otherwise end the pass. When the driver does have a record, or can't say,
// the reservation stays and the other project's attempt waits for the slot
// (#3213).
func TestProjectNotReadyReleasesOnlyAnUnstartedReservation(t *testing.T) {
	t.Parallel()
	held, other := readinessDispatchRuns[0], readinessDispatchRuns[1]
	for name, tc := range map[string]struct {
		wrap     func(exec.StageDriver) exec.StageDriver
		stale    bool
		released bool
	}{
		"driver has no record": {
			wrap:     func(driver exec.StageDriver) exec.StageDriver { return &failFirstStart{StageDriver: driver} },
			released: true,
		},
		"recorded admission is stale": {
			wrap:     func(driver exec.StageDriver) exec.StageDriver { return &failFirstStart{StageDriver: driver} },
			stale:    true,
			released: true,
		},
		"driver started it": {
			wrap: func(driver exec.StageDriver) exec.StageDriver { return &startedThenFailed{StageDriver: driver} },
		},
		"driver can't say": {
			wrap: func(driver exec.StageDriver) exec.StageDriver {
				return &inspectFails{StageDriver: &failFirstStart{StageDriver: driver}}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gate := &projectGate{}
			gate.refuse(other.project)
			// A started invocation keeps running: one that finished would
			// free its slot by its recorded export.
			f, engine, _ := newReadinessDispatchEngine(t, gate, 1000)
			recordTestUsagePoolLimit(t, f.store, 1, f.now.Add(time.Second))
			lock, err := daemonlock.Acquire(f.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			engine.databaseLock = lock
			engine.driver = tc.wrap(engine.driver)
			if _, err := engine.dispatchPendingInvocations(t.Context()); err == nil {
				t.Fatal("the injected start failure did not surface")
			}
			requireAttempt(t, f.store, held, true)
			// A crash after the reservation and before the refused start
			// released it leaves the row dispatching.
			if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				return tx.MarkOutboxDispatching(t.Context(), string(held.invocation))
			}); err != nil {
				t.Fatal(err)
			}

			if tc.stale {
				supersedeTestTrustProfile(t, f.store, engine.admission.environment.Base.Repo, held.invocation)
			}
			gate.refuse(held.project)
			started, err := engine.dispatchPendingInvocations(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			requirePauseHold(t, f.store, held.run, "not ready")
			requireAttempt(t, f.store, other, tc.released)
			wantStarted, wantStatus := 0, "dispatching"
			if tc.released {
				wantStarted, wantStatus = 1, "pending"
			}
			if started != wantStarted {
				t.Errorf("started %d, want %d", started, wantStarted)
			}
			if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
				entry, err := tx.GetOutbox(t.Context(), string(held.invocation))
				if err == nil && entry.Status != wantStatus {
					t.Errorf("held attempt's outbox status = %q, want %q", entry.Status, wantStatus)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestReadyAgainAttemptIsReservedBeforeItStarts: a recorded attempt whose
// reservation was released takes it again before the driver is asked to start
// it, so the pool counts the slot even when the daemon stops before it
// records the start (#3213).
func TestReadyAgainAttemptIsReservedBeforeItStarts(t *testing.T) {
	t.Parallel()
	gate := &projectGate{}
	held, other := readinessDispatchRuns[0], readinessDispatchRuns[1]
	gate.refuse(other.project)
	f, engine, _ := newReadinessDispatchEngine(t, gate, 1000)
	driver := &statusAtStart{StageDriver: &failFirstStart{StageDriver: engine.driver}, store: f.store}
	engine.driver = driver
	if _, err := engine.dispatchPendingInvocations(t.Context()); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	requireAttempt(t, f.store, held, true)
	if started, err := engine.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
		t.Fatalf("dispatch = %d started, err %v; want the recorded attempt alone", started, err)
	}
	if want := []string{"dispatching", "dispatching"}; !slices.Equal(driver.statuses, want) {
		t.Errorf("outbox status at each start = %q, want %q", driver.statuses, want)
	}
}

// statusAtStart records each started invocation's outbox status as the
// driver is asked to start it.
type statusAtStart struct {
	exec.StageDriver
	store    *store.Store
	statuses []string
}

func (d *statusAtStart) Start(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, string(id))
		d.statuses = append(d.statuses, entry.Status)
		return err
	}); err != nil {
		return err
	}
	return d.StageDriver.Start(ctx, id, spec)
}

// supersedeTestTrustProfile records a newer trust profile for repo, so the
// admission invocation was recorded under no longer passes current policy.
func supersedeTestTrustProfile(t *testing.T, st *store.Store, repo string, invocation domain.InvocationID) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		profile, err := tx.LatestTrustProfile(t.Context(), repo)
		if err != nil {
			return err
		}
		profile, err = domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
			Repo: profile.Repo, RepositoryID: profile.RepositoryID, PRExecution: profile.PRExecution,
			CandidateAutomationChanges: profile.CandidateAutomationChanges,
			PRGitHubTokenPermissions:   profile.PRGitHubTokenPermissions,
			CommitPlan:                 profile.CommitPlan, MessageRuleset: profile.MessageRuleset,
			WorkflowAuditDigest: "sha256:workflow-audit-2", Review: profile.Review,
		})
		if err != nil {
			return err
		}
		return tx.RecordTrustProfile(t.Context(), profile, unattendedExportEpoch.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		if _, _, err := tx.LookupExecutionAdmission(t.Context(), invocation); err == nil {
			t.Fatal("the superseded trust profile left the recorded admission current")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// inspectFails is a driver whose record of its invocations can't be read.
type inspectFails struct{ exec.StageDriver }

func (inspectFails) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{}, errors.New("injected inspect failure")
}

// recordTestUsagePoolLimit lowers the specification fixture's pool to limit
// concurrent launches.
func recordTestUsagePoolLimit(t *testing.T, st *store.Store, limit int, at time.Time) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		identity, err := tx.GetAuthIdentity(t.Context(), "auth-1")
		if err != nil {
			return err
		}
		pool, err := tx.GetUsagePool(t.Context(), identity.EffectiveUsagePool())
		if err != nil {
			return err
		}
		pool.MaxParallelExecutions = limit
		return tx.RecordUsagePool(t.Context(), pool, at)
	}); err != nil {
		t.Fatal(err)
	}
}
