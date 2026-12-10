package engine

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	routerMainPool   domain.UsagePoolID = "identity:claude-main"
	routerSecondPool domain.UsagePoolID = "identity:claude-second"
)

func (f *agentAdmissionFixture) setRoutingPolicy(
	t *testing.T, at time.Time, roles ...domain.RoutingPolicyRole,
) domain.RoutingPolicy {
	t.Helper()
	return f.setDrainingPolicy(t, at, nil, roles...)
}

func (f *agentAdmissionFixture) setDrainingPolicy(
	t *testing.T, at time.Time, drainFirst *domain.UsagePoolID, roles ...domain.RoutingPolicyRole,
) domain.RoutingPolicy {
	t.Helper()
	ctx := context.Background()
	var policy domain.RoutingPolicy
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		policy, err = tx.AppendRoutingPolicy(ctx, domain.RoutingPolicyInput{
			Roles: roles, Source: domain.RoutingPolicySourceCLISet, SetBy: "operator",
			LineupRevision: f.selection.LineupRevision, DrainFirstAccount: drainFirst,
		}, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return policy
}

const agentTestSecondEnrollment domain.ClientEnrollmentID = "claude-second/claude_code"

func order(role domain.RoleName, enrollments ...domain.ClientEnrollmentID) domain.RoutingPolicyRole {
	return domain.RoutingPolicyRole{Role: role, Enrollments: enrollments}
}

func routerLine(t *testing.T, f *agentAdmissionFixture, setBy string, provenance *domain.TaskLineProvenance, setAt time.Time) {
	t.Helper()
	f.appendLine(t, domain.TaskLineInput{
		TaskID: f.task(t, f.run.ID).ID, Role: domain.RoleImplementer, Selection: f.lineSelection(t, agentTestSecondAgent),
		Source: domain.TaskLineSourceRouter, SetBy: setBy, Provenance: provenance,
	}, setAt)
}

func policyOrder(revision int, pool domain.UsagePoolID) *domain.TaskLineProvenance {
	return &domain.TaskLineProvenance{
		PolicyRevision: revision, Tier: domain.TaskLineSelectionPolicyOrder, Pool: pool,
		RankedBy: []domain.TaskLineRankingReading{},
	}
}

func passedOver(
	enrollment domain.ClientEnrollmentID, pool domain.UsagePoolID, mark domain.ExhaustedMark,
) *domain.TaskLinePassedOverMark {
	return &domain.TaskLinePassedOverMark{
		Enrollment: enrollment, Pool: pool, Window: mark.Window, Source: mark.Source, MarkedAt: mark.SetAt, ResetsAt: mark.ResetsAt,
	}
}

func (f *agentAdmissionFixture) routeModel(t *testing.T, agent string) string {
	t.Helper()
	return f.lineSelection(t, agent).ModelID
}

func (f *agentAdmissionFixture) updatePoolUsage(
	t *testing.T, pool domain.UsagePoolID, at time.Time,
	update func(tx *store.ReadTx, record domain.PoolUsageObservation) domain.PoolUsageObservation,
) {
	t.Helper()
	ctx := context.Background()
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		record, err := tx.GetPoolUsageObservation(ctx, pool)
		if errors.Is(err, store.ErrNotFound) {
			var collector domain.ClientEnrollmentID
			if collector, err = tx.DefaultPoolCollector(ctx, pool); err == nil {
				record = domain.PoolUsageObservation{Pool: pool, Collector: collector}
			}
		}
		if err != nil {
			return err
		}
		return tx.RecordPoolUsageObservation(ctx, update(&tx.ReadTx, record), at)
	}); err != nil {
		t.Fatal(err)
	}
}

func routerWindow(model string) string {
	return "window_" + strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, strings.ToLower(model))
}

func (f *agentAdmissionFixture) markPool(
	t *testing.T, pool domain.UsagePoolID, model string, resetsAt *time.Time, at time.Time,
) domain.ExhaustedMark {
	t.Helper()
	return f.markWindow(t, pool, model, routerWindow(model), resetsAt, at)
}

func (f *agentAdmissionFixture) markWindow(
	t *testing.T, pool domain.UsagePoolID, model, window string, resetsAt *time.Time, at time.Time,
) domain.ExhaustedMark {
	t.Helper()
	f.updatePoolUsage(t, pool, at, func(_ *store.ReadTx, record domain.PoolUsageObservation) domain.PoolUsageObservation {
		entry := domain.ModelWindow{RouteModelID: model, Window: window}
		if !slices.Contains(record.ModelWindows, entry) {
			record.ModelWindows = append(slices.Clone(record.ModelWindows), entry)
			slices.SortFunc(record.ModelWindows, func(a, b domain.ModelWindow) int {
				return cmp.Or(cmp.Compare(a.RouteModelID, b.RouteModelID), cmp.Compare(a.Window, b.Window))
			})
		}
		return record.WithRefusalMark(domain.RefusalMark{
			Window: window, InvocationID: "inv-refused", ResetsAt: resetsAt, SetAt: at,
		})
	})
	return domain.ExhaustedMark{
		Window: window, Source: domain.ExhaustedMarkProviderRefusal, InvocationID: new(domain.InvocationID("inv-refused")),
		ResetsAt: resetsAt, SetAt: at,
	}
}

func (f *agentAdmissionFixture) allowWindow(t *testing.T, pool domain.UsagePoolID, model string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	f.updatePoolUsage(t, pool, at, func(tx *store.ReadTx, record domain.PoolUsageObservation) domain.PoolUsageObservation {
		generation, err := tx.CurrentEnrollmentGeneration(ctx, record.Collector)
		if err != nil {
			t.Fatal(err)
		}
		record.LastAttempt = &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: at}
		record.Windows = []domain.WindowReading{{
			Window: routerWindow(model), EnrollmentID: record.Collector, Generation: generation.Ordinal,
			Status: domain.WindowStatusAllowed, ObservedAt: at,
		}}
		return record
	})
}

func (f *agentAdmissionFixture) readWindow(
	t *testing.T, pool domain.UsagePoolID, window string, length time.Duration, resetsAt, at time.Time,
) domain.TaskLineRankingReading {
	t.Helper()
	ctx := context.Background()
	f.updatePoolUsage(t, pool, at, func(tx *store.ReadTx, record domain.PoolUsageObservation) domain.PoolUsageObservation {
		generation, err := tx.CurrentEnrollmentGeneration(ctx, record.Collector)
		if err != nil {
			t.Fatal(err)
		}
		record.LastAttempt = &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: at}
		record.Windows = append(slices.DeleteFunc(slices.Clone(record.Windows), func(r domain.WindowReading) bool {
			return r.Window == window
		}), domain.WindowReading{
			Window: window, EnrollmentID: record.Collector, Generation: generation.Ordinal,
			Status: domain.WindowStatusAllowed, ResetsAt: &resetsAt, Length: &length, ObservedAt: at,
		})
		slices.SortFunc(record.Windows, func(a, b domain.WindowReading) int { return cmp.Compare(a.Window, b.Window) })
		return record
	})
	return domain.TaskLineRankingReading{Pool: pool, Window: window, ResetsAt: resetsAt, ObservedAt: at}
}

func (f *agentAdmissionFixture) newTaskRun(t *testing.T, id domain.RunID) domain.Run {
	t.Helper()
	run := seedRunPolicy(t, f.store, domain.Run{ID: id, ProjectID: f.run.ProjectID, SpecDigest: agentTestDigest("9")}, nil)
	if f.task(t, id).ID == f.task(t, f.run.ID).ID {
		t.Fatal("the new run shares the fixture run's task")
	}
	return run
}

func (f *agentAdmissionFixture) admitRun(t *testing.T, run domain.Run, at time.Time) (domain.ExecutionAdmission, error) {
	t.Helper()
	invocation, err := domain.NewAgentInvocation(
		productionInvocationID(run.ID), []domain.ArtifactID{agentTestInputArtifact}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.engine.admission.now = func() time.Time { return at }
	admission, _, admitted, err := f.engine.admitAttempt(context.Background(),
		invocationBinding{run: run, invocation: invocation},
		domain.Stage{ID: productionStageID(run.ID), RunID: run.ID, Name: productionStageName}, invocation.ID)
	if err == nil && !admitted {
		t.Fatal("admitAttempt admitted nothing")
	}
	return admission, err
}

func (f *agentAdmissionFixture) taskLines(t *testing.T, runID domain.RunID) []domain.TaskLine {
	t.Helper()
	ctx := context.Background()
	taskID := f.task(t, runID).ID
	var lines []domain.TaskLine
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		lines, err = tx.TaskLines(ctx, taskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return lines
}

func wantRouterLines(
	t *testing.T, f *agentAdmissionFixture, runID domain.RunID, provenance *domain.TaskLineProvenance,
	setAt time.Time, want map[domain.RoleName]string,
) map[domain.RoleName]domain.TaskLine {
	t.Helper()
	taskID := f.task(t, runID).ID
	got := map[domain.RoleName]domain.TaskLine{}
	for _, line := range f.taskLines(t, runID) {
		if line.Source != domain.TaskLineSourceRouter {
			continue
		}
		got[line.Role] = line
		if f.lineAgent(line) != want[line.Role] || line.Version != 1 || line.SetBy != "router:"+string(taskID) ||
			!line.SetAt.Equal(setAt) || !reflect.DeepEqual(line.Provenance, provenance) {
			t.Errorf("%s router line = %+v (provenance %+v), want %s citing %+v at %s",
				line.Role, line, line.Provenance, want[line.Role], provenance, setAt)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("router lines = %+v, want one per role in %v", got, want)
	}
	return got
}

func wantCites(t *testing.T, admission domain.ExecutionAdmission, line domain.TaskLine, enrollment domain.ClientEnrollmentID) {
	t.Helper()
	binding := admission.AgentBinding
	if binding == nil || binding.SelectionSource != domain.AgentSelectionSourceTaskLine ||
		binding.SelectionRecordID != line.ID || binding.EnrollmentID != enrollment {
		t.Fatalf("agent binding = %+v, want line %s on %s", binding, line.ID, enrollment)
	}
}

func TestRouterPinsEveryRoleToOnePool(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleSpecifier, agentTestSecondEnrollment),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleRemediator, agentTestSecondEnrollment, agentTestEnrollment))
	before := f.taskRevision(t)

	admission, err := f.admitRun(t, f.run, agentTestAt)
	if err != nil {
		t.Fatal(err)
	}
	lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerMainPool), agentTestAt, map[domain.RoleName]string{
		domain.RoleImplementer: agentTestWriterAgent, domain.RoleRemediator: agentTestWriterAgent,
	})
	wantCites(t, admission, lines[domain.RoleImplementer], f.enrollment.ID)
	if after := f.taskRevision(t); after.EntityVersion <= before.EntityVersion || after.AsOfRevision <= before.AsOfRevision {
		t.Fatalf("task snapshot = %+v after %+v, want the routing to advance it", after, before)
	}

	routed := f.taskLines(t, f.run.ID)
	f.setRoutingPolicy(t, agentTestAt.Add(time.Minute),
		order(domain.RoleImplementer, agentTestSecondEnrollment, agentTestEnrollment))
	again, err := f.admitRun(t, f.run, agentTestAt.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantCites(t, again, lines[domain.RoleImplementer], f.enrollment.ID)
	if got := f.taskLines(t, f.run.ID); !reflect.DeepEqual(got, routed) {
		t.Fatalf("lines after a later admission = %+v, want the routing's %+v", got, routed)
	}
}

func TestRouterPassesOverAMarkedPool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleRemediator, agentTestEnrollment, agentTestSecondEnrollment))
	model := f.routeModel(t, agentTestWriterAgent)
	reset := agentTestAt.Add(time.Hour)
	mark := f.markPool(t, routerMainPool, model, &reset, agentTestAt.Add(-time.Minute))

	admission, err := f.admitRun(t, f.run, agentTestAt)
	if err != nil {
		t.Fatal(err)
	}
	provenance := policyOrder(1, routerSecondPool)
	provenance.PassedOver = passedOver(agentTestEnrollment, routerMainPool, mark)
	lines := wantRouterLines(t, f, f.run.ID, provenance, agentTestAt, map[domain.RoleName]string{
		domain.RoleImplementer: agentTestSecondAgent, domain.RoleRemediator: agentTestSecondAgent,
	})
	wantCites(t, admission, lines[domain.RoleImplementer], second.ID)
	timeline, err := f.engine.signet.GetTaskTimeline(ctx, f.task(t, f.run.ID).ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(timeline.Events, func(event domain.TaskEvent) bool {
		return event.Kind == domain.TaskEventTaskLineSet && event.Line != nil &&
			event.Line.LineID == lines[domain.RoleImplementer].ID && reflect.DeepEqual(event.Line.Provenance, provenance)
	}) {
		t.Fatalf("timeline events = %+v, want the switch", timeline.Events)
	}

	afterReset := reset.Add(time.Second)
	if again, err := f.admitRun(t, f.run, afterReset); err != nil {
		t.Fatal(err)
	} else {
		wantCites(t, again, lines[domain.RoleImplementer], second.ID)
	}
	next := f.newTaskRun(t, "run-next")
	if _, err := f.admitRun(t, next, afterReset); err != nil {
		t.Fatal(err)
	}
	wantRouterLines(t, f, next.ID, policyOrder(1, routerMainPool), afterReset, map[domain.RoleName]string{
		domain.RoleImplementer: agentTestWriterAgent, domain.RoleRemediator: agentTestWriterAgent,
	})

	marked := afterReset.Add(time.Minute)
	later := marked.Add(time.Hour)
	f.markPool(t, routerMainPool, model, &later, marked)
	f.allowWindow(t, routerMainPool, model, marked.Add(time.Minute))
	cleared := f.newTaskRun(t, "run-cleared")
	if _, err := f.admitRun(t, cleared, marked.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	wantRouterLines(t, f, cleared.ID, policyOrder(1, routerMainPool), marked.Add(2*time.Minute), map[domain.RoleName]string{
		domain.RoleImplementer: agentTestWriterAgent, domain.RoleRemediator: agentTestWriterAgent,
	})
}

func TestRouterLeavesOperatorLinesAlone(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	operator := f.submitLine(t, domain.RoleReviewer, agentTestSecondAgent)
	f.submitLine(t, domain.RoleRemediator, agentTestSecondAgent)
	f.changeLine(t, domain.RoleRemediator, "", true)
	f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleSpecifier, agentTestEnrollment),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleRemediator, agentTestSecondEnrollment),
		order(domain.RoleReviewer, agentTestEnrollment))
	reset := agentTestAt.Add(time.Hour)
	mark := f.markPool(t, routerMainPool, f.routeModel(t, agentTestWriterAgent), &reset, agentTestAt.Add(-time.Minute))

	admission, err := f.admitRun(t, f.run, agentTestAt)
	if err != nil {
		t.Fatal(err)
	}
	provenance := policyOrder(1, routerSecondPool)
	provenance.PassedOver = passedOver(agentTestEnrollment, routerMainPool, mark)
	lines := wantRouterLines(t, f, f.run.ID, provenance, agentTestAt,
		map[domain.RoleName]string{domain.RoleImplementer: agentTestSecondAgent})
	wantCites(t, admission, lines[domain.RoleImplementer], second.ID)
	if got := f.lineVersions(t, domain.RoleReviewer); len(got) != 1 || got[0].ID != operator.ID {
		t.Fatalf("reviewer lines = %+v, want the operator's alone", got)
	}
	if got := f.lineVersions(t, domain.RoleRemediator); len(got) != 2 || !got[1].Cleared {
		t.Fatalf("remediator lines = %+v, want the operator's line and its clear", got)
	}

	change := f.changeLine(t, domain.RoleImplementer, agentTestWriterAgent, false)
	again, err := f.admitRun(t, f.run, agentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wantCites(t, again, *change.Line, f.enrollment.ID)
}

func (f *agentAdmissionFixture) admitLineupSpecifier(t *testing.T, at time.Time) domain.ExecutionAdmission {
	t.Helper()
	f.engine.admission.now = func() time.Time { return at }
	admission, err := f.admitSpecifier(t, "inv-specification-0")
	if err != nil {
		t.Fatal(err)
	}
	if binding := admission.AgentBinding; binding == nil || binding.SelectionSource != domain.AgentSelectionSourceLineup {
		t.Fatalf("specifier binding = %+v, want the lineup's", binding)
	}
	return admission
}

func (f *agentAdmissionFixture) recordSpecifier(t *testing.T, admission domain.ExecutionAdmission) {
	t.Helper()
	run := f.run
	stage := domain.Stage{ID: specificationStageID(run.ID), RunID: run.ID, Name: specificationStageName}
	stage.Attempts = []domain.Attempt{{
		ID: admission.AttemptID, StageID: stage.ID, Number: 1, InvocationID: admission.InvocationID,
	}}
	run.Stages = []domain.Stage{stage}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), run); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), admission)
	}); err != nil {
		t.Fatalf("record specifier admission: %v", err)
	}
}

func TestRouterRoutesTheImplementerAfterAnUnorderedSpecifier(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour), order(domain.RoleImplementer, agentTestSecondEnrollment))
	f.recordSpecifier(t, f.admitLineupSpecifier(t, agentTestAt.Add(-time.Minute)))

	admission, err := f.admitRun(t, f.run, agentTestAt)
	if err != nil {
		t.Fatal(err)
	}
	lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerSecondPool), agentTestAt,
		map[domain.RoleName]string{domain.RoleImplementer: agentTestSecondAgent})
	wantCites(t, admission, lines[domain.RoleImplementer], agentTestSecondEnrollment)
}

func TestRouterLeavesALineupTaskOnTheLineup(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(t *testing.T, f *agentAdmissionFixture){
		"no policy": func(*testing.T, *agentAdmissionFixture) {},
		"the policy doesn't order the role": func(t *testing.T, f *agentAdmissionFixture) {
			f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour), order(domain.RoleReviewer, agentTestSecondEnrollment))
		},
		"the lineup admitted the task before a policy existed": func(t *testing.T, f *agentAdmissionFixture) {
			admission, err := f.admitRun(t, f.run, agentTestAt.Add(-time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			f.record(t, admission)
			f.setRoutingPolicy(t, agentTestAt.Add(-time.Second),
				order(domain.RoleImplementer, agentTestSecondEnrollment))
		},
		"the lineup admitted the specifier before the policy ordered it": func(t *testing.T, f *agentAdmissionFixture) {
			f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour), order(domain.RoleImplementer, agentTestSecondEnrollment))
			f.recordSpecifier(t, f.admitLineupSpecifier(t, agentTestAt.Add(-time.Minute)))
			f.setRoutingPolicy(t, agentTestAt.Add(-time.Second),
				order(domain.RoleSpecifier, agentTestSecondEnrollment),
				order(domain.RoleImplementer, agentTestSecondEnrollment))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentAdmissionFixture(t)
			f.addSecondAgent(t)
			setup(t, f)
			admission, err := f.admitRun(t, f.run, agentTestAt)
			if err != nil {
				t.Fatal(err)
			}
			if binding := admission.AgentBinding; binding == nil ||
				binding.SelectionSource != domain.AgentSelectionSourceLineup || binding.EnrollmentID != f.enrollment.ID {
				t.Fatalf("agent binding = %+v, want the lineup's", binding)
			}
			if lines := f.taskLines(t, f.run.ID); len(lines) != 0 {
				t.Fatalf("task lines = %+v, want none", lines)
			}
		})
	}
}

func TestRouterHoldsWhenEveryPoolIsMarked(t *testing.T) {
	t.Parallel()
	t.Run("until the earliest reset", func(t *testing.T) {
		f := newAgentAdmissionFixture(t)
		_, second := f.addSecondAgent(t)
		f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
			order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
		model := f.routeModel(t, agentTestWriterAgent)
		mainReset, secondReset := agentTestAt.Add(3*time.Hour), agentTestAt.Add(time.Hour)
		mainMark := f.markPool(t, routerMainPool, model, &mainReset, agentTestAt.Add(-time.Minute))
		secondMark := f.markPool(t, routerSecondPool, model, &secondReset, agentTestAt.Add(-time.Minute))

		_, err := f.admitRun(t, f.run, agentTestAt)
		if !errors.Is(err, ErrQuotaWindowExhausted) || !invocationDispatchHold(err) {
			t.Fatalf("admitAttempt = %v, want a quota window hold", err)
		}
		if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldQuotaWindowExhausted {
			t.Fatalf("hold reason = %q, %t", reason, ok)
		}
		hold := holdDetailFor(err).quotaWindow
		if hold == nil || !reflect.DeepEqual(*hold, domain.QuotaWindowHold{Pool: routerSecondPool, ExhaustedMark: secondMark}) {
			t.Fatalf("hold = %+v, want the earliest reset, %s", hold, secondMark.Window)
		}
		if lines := f.taskLines(t, f.run.ID); len(lines) != 0 {
			t.Fatalf("task lines while held = %+v, want none", lines)
		}

		freed := secondReset.Add(time.Second)
		admission, err := f.admitRun(t, f.run, freed)
		if err != nil {
			t.Fatal(err)
		}
		provenance := policyOrder(1, routerSecondPool)
		provenance.PassedOver = passedOver(agentTestEnrollment, routerMainPool, mainMark)
		lines := wantRouterLines(t, f, f.run.ID, provenance, freed,
			map[domain.RoleName]string{domain.RoleImplementer: agentTestSecondAgent})
		wantCites(t, admission, lines[domain.RoleImplementer], second.ID)
	})
	t.Run("past a mark with no reset", func(t *testing.T) {
		f := newAgentAdmissionFixture(t)
		f.addSecondAgent(t)
		f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
			order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
		model := f.routeModel(t, agentTestWriterAgent)
		reset := agentTestAt.Add(3 * time.Hour)
		f.markWindow(t, routerMainPool, model, "weekly", nil, agentTestAt.Add(-2*time.Minute))
		mainMark := f.markPool(t, routerMainPool, model, &reset, agentTestAt.Add(-time.Minute))
		f.markPool(t, routerSecondPool, model, nil, agentTestAt.Add(-time.Minute))

		_, err := f.admitRun(t, f.run, agentTestAt)
		hold := holdDetailFor(err).quotaWindow
		if !errors.Is(err, ErrQuotaWindowExhausted) || hold == nil ||
			!reflect.DeepEqual(*hold, domain.QuotaWindowHold{Pool: routerMainPool, ExhaustedMark: mainMark}) {
			t.Fatalf("admitAttempt = %v, hold %+v; want the main pool's reset", err, hold)
		}
		if lines := f.taskLines(t, f.run.ID); len(lines) != 0 {
			t.Fatalf("task lines while held = %+v, want none", lines)
		}
	})
	t.Run("with no reset, on the first agent", func(t *testing.T) {
		f := newAgentAdmissionFixture(t)
		f.addSecondAgent(t)
		f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
			order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
		model := f.routeModel(t, agentTestWriterAgent)
		f.markPool(t, routerMainPool, model, nil, agentTestAt.Add(-time.Minute))
		f.markPool(t, routerSecondPool, model, nil, agentTestAt.Add(-time.Minute))

		admission, err := f.admitRun(t, f.run, agentTestAt)
		if err != nil {
			t.Fatal(err)
		}
		lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerMainPool), agentTestAt,
			map[domain.RoleName]string{domain.RoleImplementer: agentTestWriterAgent})
		wantCites(t, admission, lines[domain.RoleImplementer], f.enrollment.ID)
	})
}

func TestRoutedLaterRoleHoldsOnItsPool(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*agentAdmissionFixture, ReviewRole) {
		t.Helper()
		f := newAgentAdmissionFixture(t)
		routed, _ := f.reviewTree(t)
		selection := f.selection
		f.engine.admission.environment.Agents = &selection
		f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
			order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
			order(domain.RoleReviewer, agentTestEnrollment, agentTestSecondEnrollment))
		return f, routed
	}
	reset := agentTestAt.Add(time.Hour)
	wantHeld := func(t *testing.T, err error, mark domain.ExhaustedMark) {
		t.Helper()
		if !errors.Is(err, ErrQuotaWindowExhausted) {
			t.Fatalf("admission = %v, want a quota window hold", err)
		}
		if hold := holdDetailFor(err).quotaWindow; hold == nil ||
			!reflect.DeepEqual(*hold, domain.QuotaWindowHold{Pool: routerMainPool, ExhaustedMark: mark}) {
			t.Fatalf("hold = %+v, want %+v on %s", hold, mark, routerMainPool)
		}
	}

	t.Run("writer", func(t *testing.T) {
		f, routed := setup(t)
		if _, err := f.selection.AdmitReview(context.Background(), f.store, routed, f.run.ID, "review-1",
			domain.BackendFreshVMReadOnlyVolumeHandoff, agentTestAt); err != nil {
			t.Fatal(err)
		}
		lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerMainPool), agentTestAt, map[domain.RoleName]string{
			domain.RoleImplementer: agentTestWriterAgent, domain.RoleReviewer: agentTestReviewerAgent,
		})
		routedLines := f.taskLines(t, f.run.ID)
		mark := f.markPool(t, routerMainPool, f.routeModel(t, agentTestWriterAgent), &reset, agentTestAt.Add(time.Minute))
		_, err := f.admitRun(t, f.run, agentTestAt.Add(2*time.Minute))
		wantHeld(t, err, mark)
		if !invocationDispatchHold(err) {
			t.Fatal("the hold was not classified as an invocation hold")
		}

		admission, err := f.admitRun(t, f.run, reset.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		wantCites(t, admission, lines[domain.RoleImplementer], f.enrollment.ID)
		if got := f.taskLines(t, f.run.ID); !reflect.DeepEqual(got, routedLines) {
			t.Fatalf("lines = %+v, want the routing's %+v", got, routedLines)
		}
	})
	t.Run("reviewer", func(t *testing.T) {
		f, routed := setup(t)
		if _, err := f.admitRun(t, f.run, agentTestAt); err != nil {
			t.Fatal(err)
		}
		lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerMainPool), agentTestAt, map[domain.RoleName]string{
			domain.RoleImplementer: agentTestWriterAgent, domain.RoleReviewer: agentTestReviewerAgent,
		})
		mark := f.markPool(t, routerMainPool, f.routeModel(t, agentTestReviewerAgent), &reset,
			agentTestAt.Add(time.Minute))
		_, err := f.selection.AdmitReview(context.Background(), f.store, routed, f.run.ID, "review-1",
			domain.BackendFreshVMReadOnlyVolumeHandoff, agentTestAt.Add(2*time.Minute))
		wantHeld(t, err, mark)
		if errors.Is(err, ErrAgentNotAdmissible) {
			t.Fatalf("a hold reads as a refusal: %v", err)
		}

		admission, err := f.selection.AdmitReview(context.Background(), f.store, routed, f.run.ID, "review-1",
			domain.BackendFreshVMReadOnlyVolumeHandoff, reset.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if admission.AgentBinding.SelectionSource != domain.AgentSelectionSourceTaskLine ||
			admission.AgentBinding.SelectionRecordID != lines[domain.RoleReviewer].ID {
			t.Fatalf("review binding = %+v, want the reviewer's router line", admission.AgentBinding)
		}
	})
}

func TestRouterWritesOnlyWhenItRoutes(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	ctx := context.Background()
	route := func(t *testing.T, at time.Time) (error, bool) {
		t.Helper()
		before := serverRevision(t, f.store)
		err := f.selection.routeBeforeAdmission(ctx, f.store, f.run.ID, domain.RoleImplementer, at)
		return err, serverRevision(t, f.store) != before
	}
	if err, moved := route(t, agentTestAt); err != nil || moved {
		t.Fatalf("with no policy = %v, moved %t; want nil, still", err, moved)
	}

	f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
	model := f.routeModel(t, agentTestWriterAgent)
	reset := agentTestAt.Add(time.Hour)
	f.markPool(t, routerMainPool, model, &reset, agentTestAt.Add(-time.Minute))
	f.markPool(t, routerSecondPool, model, &reset, agentTestAt.Add(-time.Minute))
	if err, moved := route(t, agentTestAt); !errors.Is(err, ErrQuotaWindowExhausted) || moved {
		t.Fatalf("every pool held = %v, moved %t; want a hold, still", err, moved)
	}

	freed := reset.Add(time.Second)
	if err, moved := route(t, freed); err != nil || !moved {
		t.Fatalf("routed = %v, moved %t; want nil, moved", err, moved)
	}
	if err, moved := route(t, freed); err != nil || moved {
		t.Fatalf("already routed = %v, moved %t; want nil, still", err, moved)
	}
}

func TestRouterCitesThePolicyInEffect(t *testing.T) {
	t.Parallel()
	t.Run("an earlier revision", func(t *testing.T) {
		f := newAgentAdmissionFixture(t)
		f.addSecondAgent(t)
		f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour), order(domain.RoleImplementer, agentTestEnrollment))
		f.setRoutingPolicy(t, agentTestAt.Add(time.Minute), order(domain.RoleImplementer, agentTestSecondEnrollment))

		admission, err := f.admitRun(t, f.run, agentTestAt)
		if err != nil {
			t.Fatal(err)
		}
		lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerMainPool), agentTestAt,
			map[domain.RoleName]string{domain.RoleImplementer: agentTestWriterAgent})
		wantCites(t, admission, lines[domain.RoleImplementer], f.enrollment.ID)
	})
	t.Run("none yet", func(t *testing.T) {
		f := newAgentAdmissionFixture(t)
		f.addSecondAgent(t)
		f.setRoutingPolicy(t, agentTestAt.Add(time.Minute), order(domain.RoleImplementer, agentTestSecondEnrollment))

		if _, err := f.admitRun(t, f.run, agentTestAt); err != nil {
			t.Fatal(err)
		}
		if lines := f.taskLines(t, f.run.ID); len(lines) != 0 {
			t.Fatalf("task lines = %+v, want the lineup", lines)
		}
	})
}

func TestRouterRanksPoolsByTier(t *testing.T) {
	t.Parallel()
	const weekly, fiveHour = "seven_day", "five_hour"
	week := 7 * 24 * time.Hour
	observed := agentTestAt.Add(-time.Minute)
	soonest := func(pool domain.UsagePoolID, ranked ...domain.TaskLineRankingReading) *domain.TaskLineProvenance {
		return &domain.TaskLineProvenance{
			PolicyRevision: 1, Tier: domain.TaskLineSelectionSoonestReset, Pool: pool, RankedBy: ranked,
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, f *agentAdmissionFixture, model string) (string, *domain.TaskLineProvenance)
		drain *domain.UsagePoolID
	}{
		{
			name: "the soonest weekly reset leads the policy's order",
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				main := f.readWindow(t, routerMainPool, weekly, week, agentTestAt.Add(5*24*time.Hour), observed)
				second := f.readWindow(t, routerSecondPool, weekly, week, agentTestAt.Add(2*24*time.Hour), observed)
				return agentTestSecondAgent, soonest(routerSecondPool, second, main)
			},
		},
		{
			name: "the soonest of several weekly windows ranks a pool",
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				main := f.readWindow(t, routerMainPool, weekly, week, agentTestAt.Add(3*24*time.Hour), observed)
				f.readWindow(t, routerSecondPool, weekly, week, agentTestAt.Add(4*24*time.Hour), observed)
				second := f.readWindow(t, routerSecondPool, "seven_day_extra", week, agentTestAt.Add(2*24*time.Hour),
					observed.Add(time.Second))
				return agentTestSecondAgent, soonest(routerSecondPool, second, main)
			},
		},
		{
			name: "equal resets keep the policy's order",
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				reset := agentTestAt.Add(2 * 24 * time.Hour)
				main := f.readWindow(t, routerMainPool, weekly, week, reset, observed)
				second := f.readWindow(t, routerSecondPool, weekly, week, reset, observed)
				return agentTestWriterAgent, soonest(routerMainPool, main, second)
			},
		},
		{
			name: "a known reset leads a pool with none",
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				second := f.readWindow(t, routerSecondPool, weekly, week, agentTestAt.Add(6*24*time.Hour), observed)
				return agentTestSecondAgent, soonest(routerSecondPool, second)
			},
		},
		{
			name: "a reset already passed ranks nothing",
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				f.readWindow(t, routerSecondPool, weekly, week, agentTestAt, observed)
				return agentTestWriterAgent, policyOrder(1, routerMainPool)
			},
		},
		{
			name: "a window that isn't weekly ranks nothing",
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				f.readWindow(t, routerSecondPool, fiveHour, 5*time.Hour, agentTestAt.Add(time.Hour), observed)
				return agentTestWriterAgent, policyOrder(1, routerMainPool)
			},
		},
		{
			name: "a marked pool keeps its rank and is passed over",
			setup: func(t *testing.T, f *agentAdmissionFixture, model string) (string, *domain.TaskLineProvenance) {
				main := f.readWindow(t, routerMainPool, weekly, week, agentTestAt.Add(5*24*time.Hour), observed)
				second := f.readWindow(t, routerSecondPool, weekly, week, agentTestAt.Add(2*24*time.Hour), observed)
				reset := agentTestAt.Add(time.Hour)
				mark := f.markPool(t, routerSecondPool, model, &reset, observed.Add(time.Second))
				provenance := soonest(routerMainPool, second, main)
				provenance.PassedOver = passedOver(agentTestSecondEnrollment, routerSecondPool, mark)
				return agentTestWriterAgent, provenance
			},
		},
		{
			name:  "the drain-first account leads every reset",
			drain: new(routerSecondPool),
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				main := f.readWindow(t, routerMainPool, weekly, week, agentTestAt.Add(24*time.Hour), observed)
				f.readWindow(t, routerSecondPool, weekly, week, agentTestAt.Add(2*24*time.Hour), observed)
				return agentTestSecondAgent, &domain.TaskLineProvenance{
					PolicyRevision: 1, Tier: domain.TaskLineSelectionDrainFirstAccount, Pool: routerSecondPool,
					RankedBy: []domain.TaskLineRankingReading{main},
				}
			},
		},
		{
			name:  "a marked drain-first account is passed over",
			drain: new(routerSecondPool),
			setup: func(t *testing.T, f *agentAdmissionFixture, model string) (string, *domain.TaskLineProvenance) {
				reset := agentTestAt.Add(time.Hour)
				mark := f.markPool(t, routerSecondPool, model, &reset, observed)
				provenance := policyOrder(1, routerMainPool)
				provenance.PassedOver = passedOver(agentTestSecondEnrollment, routerSecondPool, mark)
				return agentTestWriterAgent, provenance
			},
		},
		{
			name:  "a drain-first account the role has no agent on ranks nothing",
			drain: new(domain.UsagePoolID("identity:claude-elsewhere")),
			setup: func(t *testing.T, f *agentAdmissionFixture, _ string) (string, *domain.TaskLineProvenance) {
				second := f.readWindow(t, routerSecondPool, weekly, week, agentTestAt.Add(2*24*time.Hour), observed)
				return agentTestSecondAgent, soonest(routerSecondPool, second)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentAdmissionFixture(t)
			f.addSecondAgent(t)
			f.setDrainingPolicy(t, agentTestAt.Add(-time.Hour), tc.drain,
				order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
			agent, provenance := tc.setup(t, f, f.routeModel(t, agentTestWriterAgent))

			if _, err := f.admitRun(t, f.run, agentTestAt); err != nil {
				t.Fatal(err)
			}
			wantRouterLines(t, f, f.run.ID, provenance, agentTestAt, map[domain.RoleName]string{domain.RoleImplementer: agent})
		})
	}
}

func (f *agentAdmissionFixture) setPreUnitPolicy(t *testing.T, role domain.RoleName, agents ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"revision": 1, "roles": []map[string]any{{"role": role, "agents": agents}},
		"source": domain.RoutingPolicySourceCLISet, "set_by": "cli:operator", "set_at": "2026-09-01T11:00:00Z",
		"lineup_revision": f.selection.LineupRevision, "drain_first_account": nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `
INSERT INTO routing_policies (revision, source, set_by, set_at, lineup_revision, drain_first_account, body)
VALUES (1, 'cli_routing_set', 'cli:operator', '2026-09-01T11:00:00Z', ?, NULL, ?)`,
		f.selection.LineupRevision, string(body)); err != nil {
		t.Fatal(err)
	}
}

func TestAPreUnitRevisionOrdersNothing(t *testing.T) {
	t.Parallel()
	t.Run("routes nothing", func(t *testing.T) {
		t.Parallel()
		f := newAgentAdmissionFixture(t)
		f.addSecondAgent(t)
		f.setPreUnitPolicy(t, domain.RoleImplementer, agentTestSecondAgent, agentTestWriterAgent)
		admission, err := f.admitRun(t, f.run, agentTestAt)
		if err != nil {
			t.Fatal(err)
		}
		if lines := f.taskLines(t, f.run.ID); len(lines) != 0 {
			t.Fatalf("router lines = %+v, want none", lines)
		}
		if binding := admission.AgentBinding; binding == nil ||
			binding.SelectionSource != domain.AgentSelectionSourceLineup || binding.EnrollmentID != f.enrollment.ID {
			t.Fatalf("agent binding = %+v, want the lineup's on %s", binding, f.enrollment.ID)
		}
	})
	t.Run("refuses a pre-unit router line", func(t *testing.T) {
		t.Parallel()
		f := newAgentAdmissionFixture(t)
		f.addSecondAgent(t)
		f.setPreUnitPolicy(t, domain.RoleImplementer, agentTestWriterAgent, agentTestSecondAgent)
		routerLine(t, f, routerSetBy(f.task(t, f.run.ID).ID), policyOrder(1, routerSecondPool), agentTestAt.Add(-time.Minute))
		_, err := f.admitRun(t, f.run, agentTestAt)
		if !errors.Is(err, ErrAgentNotAdmissible) ||
			!strings.Contains(err.Error(), "routing policy revision 1 does not order the line's selection for its role") {
			t.Fatalf("admit = %v, want the line refused as unordered", err)
		}
	})
}

func TestRouterSkipsAnEnrollmentThatCannotServeTheLineup(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	f.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
	f.recordCatalog(t, agentTestEnrollment, "claude-other-test", "high")
	admission, err := f.admitRun(t, f.run, agentTestAt)
	if err != nil {
		t.Fatal(err)
	}
	lines := wantRouterLines(t, f, f.run.ID, policyOrder(1, routerSecondPool), agentTestAt,
		map[domain.RoleName]string{domain.RoleImplementer: agentTestSecondAgent})
	wantCites(t, admission, lines[domain.RoleImplementer], second.ID)
}
