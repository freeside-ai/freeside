package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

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
// settings, both on the trusted repository until a test edits one.
func newReadinessDispatchEngine(
	t *testing.T, gate *projectGate,
) (f specificationFixture, engine *Engine, projects map[domain.ProjectID]ProjectAuthority) {
	t.Helper()
	f = newSpecificationFixture(t, false, 4)
	driver := f.newDriver(t)
	for _, r := range readinessDispatchRuns {
		if err := specifyfake.Script(driver, r.invocation, 0, 0, specify.Output{Specification: &specify.Specification{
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
			f, engine, projects := newReadinessDispatchEngine(t, gate)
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
