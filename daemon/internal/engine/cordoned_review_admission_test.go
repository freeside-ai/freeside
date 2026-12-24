package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var cordonedReviewAt = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func cordonedReviewAgent(t *testing.T, adapter func() (domain.AdapterFragment, error)) ReviewRoleAgent {
	t.Helper()
	fragment, err := adapter()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := agentbaseline.RoleLaunch(domain.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	return ReviewRoleAgent{RoleAgent: RoleAgent{Adapter: fragment}, launch: launch}
}

func recordCordonedReviewProof(
	t *testing.T, st *store.Store, agent ReviewRoleAgent, stage domain.StageName,
) {
	t.Helper()
	record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: agent.Adapter.Digest, RunnerClass: domain.BackendCordonedHostProcess, Launch: &stage,
		Outcome: domain.ConformancePassed, ProvedAt: cordonedReviewAt.Add(-time.Minute),
		ProvedCapabilities: domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
			domain.LaunchCapContextSeverance, domain.LaunchCapAuxiliaryInferenceControl)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(t.Context(), record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCordonedReviewCoverageNeedsTheReviewLaunchsCordonedRow(t *testing.T) {
	t.Parallel()
	claude := func(t *testing.T) ReviewRoleAgent { return cordonedReviewAgent(t, agentbaseline.ClaudeWardAdapter) }
	codex := func(t *testing.T) ReviewRoleAgent { return cordonedReviewAgent(t, agentbaseline.CodexReviewAdapter) }
	for _, tc := range []struct {
		name    string
		agent   func(*testing.T) ReviewRoleAgent
		record  func(*testing.T, *store.Store, ReviewRoleAgent)
		covered bool
	}{
		{name: "claude without a row", agent: claude},
		{
			name: "claude proved for the review launch under the cordon", agent: claude, covered: true,
			record: func(t *testing.T, st *store.Store, agent ReviewRoleAgent) {
				recordCordonedReviewProof(t, st, agent, agent.launch.Stage)
			},
		},
		{
			name: "claude proved only for the implementation launch", agent: claude,
			record: func(t *testing.T, st *store.Store, agent ReviewRoleAgent) {
				recordCordonedReviewProof(t, st, agent, domain.StageNameImplementation)
			},
		},
		{name: "codex without a row", agent: codex},
		{
			name: "codex proved for the review launch under the cordon", agent: codex, covered: true,
			record: func(t *testing.T, st *store.Store, agent ReviewRoleAgent) {
				recordCordonedReviewProof(t, st, agent, agent.launch.Stage)
			},
		},
		{
			name: "codex while only claude is proved", agent: codex,
			record: func(t *testing.T, st *store.Store, agent ReviewRoleAgent) {
				recordCordonedReviewProof(t, st, claude(t), agent.launch.Stage)
			},
		},
		{name: "antigravity", agent: func(t *testing.T) ReviewRoleAgent {
			return cordonedReviewAgent(t, agentbaseline.AntigravityReviewAdapter)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			agent := tc.agent(t)
			if tc.record != nil {
				tc.record(t, st, agent)
			}
			err := CheckCordonedReviewCoverage(t.Context(), st, agent)
			if tc.covered {
				if err != nil {
					t.Fatalf("coverage = %v, want covered", err)
				}
				return
			}
			var refusal *AgentAdmissionRefusal
			if !errors.As(err, &refusal) || !errors.Is(err, ErrAgentNotAdmissible) ||
				refusal.Refusal.Check != domain.AdmissionCheckAgentLaunchCoverage ||
				refusal.Refusal.LaunchStage == nil || *refusal.Refusal.LaunchStage != agent.launch.Stage {
				t.Fatalf("coverage = %v, want a launch-coverage refusal naming %s", err, agent.launch.Stage)
			}
		})
	}
}

type cordonedReviewGate struct {
	store *store.Store
	w     *productionPublicationWorkflow
}

func newCordonedReviewGate(t *testing.T, project ProjectAuthority) cordonedReviewGate {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	recordFakeReviewIdentities(t, st)
	w := &productionPublicationWorkflow{
		store: st, workDir: t.TempDir(), reviewAdmitter: fake.AdmitReview,
		now:              func() time.Time { return cordonedReviewAt },
		launchBound:      runnerio.LaunchBound{BudgetMiB: 4096, RuntimeVersion: runnerio.RuntimeNone},
		projectAuthority: FixedProjectAuthority(project),
		proveCordonedReview: func(context.Context) (store.CordonedReviewProof, error) {
			return store.CordonedReviewProof{
				OperatingMode: domain.ModeAttendedDev,
				Capabilities:  exec.NewCapabilitySet(domain.CordonedCapabilities()...).Snapshot(),
			}, nil
		},
	}
	return cordonedReviewGate{store: st, w: w}
}

func (g cordonedReviewGate) putRun(t *testing.T, runID domain.RunID) {
	t.Helper()
	run := domain.Run{ID: runID, ProjectID: "project-shadow", SpecDigest: shadowTestDigest("3"), PolicyDigest: shadowTestDigest("2")}
	if err := g.store.Write(t.Context(), func(tx *store.WriteTx) error { return tx.PutRun(t.Context(), run) }); err != nil {
		t.Fatal(err)
	}
}

func (g cordonedReviewGate) refuseRetiredWard(
	t *testing.T, role domain.RoleName, runID domain.RunID, id domain.InvocationID,
) {
	t.Helper()
	g.w.reviewAdmitter = func(
		context.Context, domain.RoleName, domain.RunID, domain.InvocationID, domain.RunnerBackendClass, time.Time,
	) (domain.ReviewAdmission, error) {
		t.Errorf("the %s reached its admitter", role)
		return domain.ReviewAdmission{}, errors.New("unreachable")
	}
	_, err := g.w.ensureReviewAdmission(t.Context(), role, runID, id)
	if !errors.Is(err, domain.ErrWardRetired) || !reviewLaunchRefusal(err) {
		t.Fatalf("%s admission = %v, want ErrWardRetired as a launch refusal", role, err)
	}
	if err := g.w.holdReviewForCapacity(t.Context(), runID, id, err); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, g.store, runID); hold == nil || hold.Reason != domain.HoldAdmissionPolicyRefused {
		t.Fatalf("hold = %+v, want %s", hold, domain.HoldAdmissionPolicyRefused)
	}
	if _, found, err := g.w.storedReviewAdmission(t.Context(), role, runID, id); err != nil || found {
		t.Fatalf("stored %s admission = %t, %v; want none", role, found, err)
	}
}

func cordonedProject(moved bool, mode domain.ExecutionMode) ProjectAuthority {
	return ProjectAuthority{
		ProjectID: "project-shadow", Repo: "owner/repo", RepositoryID: 1, BaseRef: "refs/heads/main",
		ExecutionMode: &mode, MovedToCordoned: moved,
	}
}

func TestReviewStartsOnlyCordonedForAMovedCordonedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		project  ProjectAuthority
		cordoned bool
	}{
		{name: "moved cordoned task", project: cordonedProject(true, domain.ExecutionModeCordoned), cordoned: true},
		{name: "moved ward task", project: cordonedProject(true, domain.ExecutionModeWard)},
		{name: "unmoved project", project: cordonedProject(false, domain.ExecutionModeCordoned)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			g := newCordonedReviewGate(t, tc.project)
			runID := domain.RunID("run-review-class")
			g.putRun(t, runID)
			if tc.cordoned {
				fillMemory(t, g.store, runID, 4096, 4096, cordonedReviewAt)
			}
			id := ProductionReviewInvocationID(runID, 1)
			if !tc.cordoned {
				for _, role := range []domain.RoleName{domain.RoleReviewer, domain.RoleShadowReviewer} {
					g.refuseRetiredWard(t, role, runID, id)
				}
				return
			}
			admission, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
			if err != nil {
				t.Fatal(err)
			}
			if !admission.Cordoned() {
				t.Fatalf("admission runs as %s on %q, want the cordon", admission.Class(), admission.Host())
			}
			wantHost := domain.DaemonHostID
			if admission.Host() != wantHost {
				t.Fatalf("admission host = %q, want %q", admission.Host(), wantHost)
			}
		})
	}
}

func TestCordonedReviewRefusalsHoldTheRunAndAdmitNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		adjust func(*testing.T, cordonedReviewGate)
		want   domain.RunHoldReason
	}{
		{
			name:   "no cordon composed on the daemon's host",
			adjust: func(_ *testing.T, g cordonedReviewGate) { g.w.proveCordonedReview = nil },
			want:   domain.HoldBackendNotConformant,
		},
		{
			name: "unattended with no recorded proof of the class",
			adjust: func(_ *testing.T, g cordonedReviewGate) {
				g.w.proveCordonedReview = func(context.Context) (store.CordonedReviewProof, error) {
					return store.CordonedReviewProof{
						OperatingMode: domain.ModeUnattended, ConfigurationDigest: shadowTestDigest("c"),
						Capabilities: exec.NewCapabilitySet(domain.CordonedCapabilities()...).Snapshot(),
					}, nil
				}
			},
			want: domain.HoldBackendNotConformant,
		},
		{
			name: "codex reviewer with no covering row",
			adjust: func(t *testing.T, g cordonedReviewGate) {
				agent := cordonedReviewAgent(t, agentbaseline.CodexReviewAdapter)
				g.w.reviewAdmitter = func(
					ctx context.Context, _ domain.RoleName, _ domain.RunID, _ domain.InvocationID,
					_ domain.RunnerBackendClass, _ time.Time,
				) (domain.ReviewAdmission, error) {
					return domain.ReviewAdmission{}, CheckCordonedReviewCoverage(ctx, g.store, agent)
				}
			},
			want: domain.HoldAdmissionPolicyRefused,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeCordoned))
			tc.adjust(t, g)
			runID := domain.RunID("run-review-refused")
			g.putRun(t, runID)
			id := ProductionReviewInvocationID(runID, 1)
			_, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
			if !reviewLaunchRefusal(err) {
				t.Fatalf("admission = %v, want a cordoned review refusal", err)
			}
			if err := g.w.holdReviewForCapacity(ctx, runID, id, err); err != nil {
				t.Fatal(err)
			}
			hold := storedRunHold(t, g.store, runID)
			if hold == nil || hold.Reason != tc.want {
				t.Fatalf("hold = %+v, want %s", hold, tc.want)
			}
			if tc.want == domain.HoldAdmissionPolicyRefused &&
				(hold.Detail == nil || hold.Detail.Check != domain.AdmissionCheckAgentLaunchCoverage) {
				t.Fatalf("hold detail = %+v, want the launch-coverage refusal", hold.Detail)
			}
			if _, found, err := g.w.storedReviewAdmission(ctx, domain.RoleReviewer, runID, id); err != nil || found {
				t.Fatalf("stored admission = %t, %v; want none", found, err)
			}
		})
	}
}

func TestCordonedReviewHoldsAPlaceUntilItsOutcomeIsReady(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeCordoned))
	one := 1
	if err := g.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCordonedCountOverride(ctx, domain.DaemonHostID, &one)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first, second := domain.RunID("run-review-first"), domain.RunID("run-review-second")
	g.putRun(t, first)
	g.putRun(t, second)
	firstID, secondID := ProductionReviewInvocationID(first, 1), ProductionReviewInvocationID(second, 1)
	if _, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, first, firstID); err != nil {
		t.Fatal(err)
	}
	if err := g.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewRequest(ctx, string(firstID), []byte(`{"invocation_id":"`+string(firstID)+`"}`))
	}); err != nil {
		t.Fatal(err)
	}

	_, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, second, secondID)
	if !errors.Is(err, domain.ErrCordonedLaunchCap) {
		t.Fatalf("second admission = %v, want the cordoned launch cap", err)
	}
	if err := g.w.holdReviewForCapacity(ctx, second, secondID, err); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, g.store, second); hold == nil || hold.Reason != domain.HoldCordonedLaunchCap ||
		!launchWaiting(t, g.store, secondID) {
		t.Fatalf("hold = %+v, want the second review waiting for a cordoned place", hold)
	}

	if err := g.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordCodexReviewOutcome(ctx, string(firstID), []byte(`{"invocation_id":"`+string(firstID)+`"}`)); err != nil {
			return err
		}
		return tx.MarkCodexReviewOutcomeReady(ctx, string(firstID))
	}); err != nil {
		t.Fatal(err)
	}
	admission, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, second, secondID)
	if err != nil || !admission.Cordoned() {
		t.Fatalf("second admission after the first's outcome = %+v, %v; want a cordoned admission", admission, err)
	}
	if hold := storedRunHold(t, g.store, second); hold != nil || launchWaiting(t, g.store, secondID) {
		t.Fatalf("hold = %+v after admission, want it and the wait cleared", hold)
	}
}

func TestRefusedCordonedShadowReviewIsAbandonedWithAnAdvisory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	g := newCordonedReviewGate(t, cordonedProject(true, domain.ExecutionModeCordoned))
	abandoned := 0
	g.w.shadowReviewFailure = func(domain.RunID, int, domain.ReviewFailureClass, error) { abandoned++ }
	one := 1
	if err := g.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCordonedCountOverride(ctx, domain.DaemonHostID, &one)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	holder := domain.RunID("run-place-holder")
	g.putRun(t, holder)
	holderID := ProductionReviewInvocationID(holder, 1)
	if _, err := g.w.ensureReviewAdmission(ctx, domain.RoleReviewer, holder, holderID); err != nil {
		t.Fatal(err)
	}
	if err := g.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewRequest(ctx, string(holderID), []byte(`{"invocation_id":"`+string(holderID)+`"}`))
	}); err != nil {
		t.Fatal(err)
	}
	runID := domain.RunID("run-shadow-refused")
	g.putRun(t, runID)
	task := productionPublicationTask{RunID: runID, ProjectID: "project-shadow"}
	routed := domain.ReviewRecord{RunID: runID, Round: 1, CompletedAt: cordonedReviewAt.Add(-time.Minute)}
	id := ProductionShadowReviewInvocationID(runID, 1)

	_, err := g.w.ensureReviewAdmission(ctx, domain.RoleShadowReviewer, runID, id)
	if complete, err := g.w.refuseShadowReviewAdmission(ctx, task, routed, id, err); err != nil || complete {
		t.Fatalf("shadow at a full count = complete %t, %v; want it waiting", complete, err)
	}
	if hold := storedRunHold(t, g.store, runID); hold == nil || hold.Reason != domain.HoldCordonedLaunchCap ||
		!launchWaiting(t, g.store, id) {
		t.Fatalf("hold = %+v, want the shadow review waiting for a cordoned place", hold)
	}

	g.w.proveCordonedReview = nil
	_, err = g.w.ensureReviewAdmission(ctx, domain.RoleShadowReviewer, runID, id)
	complete, err := g.w.refuseShadowReviewAdmission(ctx, task, routed, id, err)
	if err != nil || !complete || abandoned != 1 {
		t.Fatalf("refused shadow = complete %t, abandoned %d, %v", complete, abandoned, err)
	}
	if err := g.store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, shadowReviewRefusedItemID(id))
		if err == nil && (item.Type != domain.AttentionSystemHealth || item.HealthDiagnostic == nil ||
			item.HealthDiagnostic.Code != shadowReviewRefusedDiagnosticCode) {
			t.Errorf("item = %+v, want the shadow refusal advisory", item)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, g.store, runID); hold != nil || launchWaiting(t, g.store, id) {
		t.Fatalf("the refused shadow review left hold %+v or its wait", hold)
	}
}
