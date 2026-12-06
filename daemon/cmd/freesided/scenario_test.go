package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const scenarioWaitBound = 3 * time.Minute

func TestScenarioRefusedBeforeStoreOpens(t *testing.T) {
	t.Parallel()
	clean := daemoncompose.CleanScenario()
	for _, tc := range []struct {
		name string
		cfg  config
		want string
	}{
		{"prod", config{Scenario: &clean, Environment: environmentProd}, "-driver scenario requires -environment ephemeral"},
		{"dev", config{Scenario: &clean, Environment: environmentDev}, "-driver scenario requires -environment ephemeral"},
		{"unset tier", config{Scenario: &clean}, `environment "" is not prod, dev, or ephemeral`},
		{"beside fake", config{Scenario: &clean, Environment: environmentEphemeral, FakeDriverEnabled: true}, "-driver scenario cannot run beside another driver"},
		{"beside claude", config{Scenario: &clean, Environment: environmentEphemeral, Claude: &daemoncompose.ClaudeDriverConfig{}}, "-driver scenario cannot run beside another driver"},
		{"seed fixture", config{Scenario: &clean, Environment: environmentEphemeral, SeedFixture: "representative"}, "-seed-fixture requires -driver disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			tc.cfg.DBPath = dbPath
			tc.cfg.ListenAddr = "127.0.0.1:0"
			_, err := run(t.Context(), nil, tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run = %v, want an error containing %q", err, tc.want)
			}
			if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused start touched the store: %v", err)
			}
		})
	}
}

func TestScenarioFromFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		execution executionMode
		scenario  string
		want      string
		err       string
	}{
		{name: "scenario driver", execution: executionScenario, scenario: "clean", want: "clean"},
		{name: "quota scenario", execution: executionScenario, scenario: "quota-park", want: "quota-park"},
		{name: "other driver", execution: executionFake},
		{name: "no name", execution: executionScenario, err: "-driver scenario requires -scenario NAME"},
		{name: "unknown name", execution: executionScenario, scenario: "nope", err: "not one of: clean"},
		{name: "name without driver", execution: executionDisabled, scenario: "clean", err: "-scenario requires -driver scenario"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			played, err := scenarioFromFlags(tc.execution, tc.scenario)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("scenarioFromFlags = %v, want an error containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if played != nil {
				got = played.Name
			}
			if got != tc.want {
				t.Fatalf("scenarioFromFlags played %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScenarioCleanRunPublishes(t *testing.T) {
	t.Parallel()
	clean := daemoncompose.CleanScenario()
	cfg := scenarioConfig(t, &clean)
	h := startDaemon(t, cfg)
	submitted := submitAndApproveScenario(t, h, cfg)

	ready := waitForScenarioItem(t, h.Attention, domain.ItemID("production-ready-"+string(submitted.RunID)))
	if ready.Item.Type != domain.AttentionReadyForFinalReview {
		t.Fatalf("publication item type = %q, want %q", ready.Item.Type, domain.AttentionReadyForFinalReview)
	}
	assertScenarioPublished(t, h.Attention, submitted.TaskID, submitted.RunID)
	source, err := openObservation(t.Context(), cfg.DBPath, verify.RecipeDigest(daemoncompose.ScenarioRecipe))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.ObserveSnapshot(t.Context(), submitted.RunID); err != nil {
		t.Fatalf("observe through the daemon with the scenario recipe: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	restarted := startDaemon(t, cfg)
	assertScenarioPublished(t, restarted.Attention, submitted.TaskID, submitted.RunID)
	if err := restarted.Close(); err != nil {
		t.Fatalf("close restarted daemon: %v", err)
	}
}

func TestScenarioTwoProjectsEachPublishTheirOwn(t *testing.T) {
	t.Parallel()
	two := daemoncompose.TwoProjectsScenario()
	projects := two.Projects()
	var arrived atomic.Int64
	together := make(chan struct{})
	two.PublicationTransitionHook = func(transition engine.DurableTransition, side engine.DurableTransitionSide) error {
		if transition != engine.DurableTransitionPublicationEffect || side != engine.DurableTransitionBefore {
			return nil
		}
		if arrived.Add(1) == int64(len(projects)) {
			close(together)
		}
		select {
		case <-together:
			return nil
		case <-t.Context().Done():
			return t.Context().Err()
		}
	}
	cfg := scenarioConfig(t, &two)
	h := startDaemon(t, cfg)
	recordScenarioDevice(t, h)
	submitted := make([]submitResult, len(projects))
	for i, project := range projects {
		submitted[i] = submitScenarioProject(t, cfg, project)
		approveScenarioSpecification(t, h, submitted[i].RunID)
	}
	for i, project := range projects {
		run := submitted[i].RunID
		assertScenarioPublished(t, h.Attention, submitted[i].TaskID, run)
		if opened := scenarioPullRequest(t, h.Attention, submitted[i].TaskID, run); opened.Repo != project.Repo {
			t.Errorf("%s published %+v, want a pull request in %s", project.ID, opened, project.Repo)
		}
		admission := scenarioAdmission(t, h.Store, run)
		if base := admission.Base; base.Repo != project.Repo || base.RepositoryID != project.RepositoryID {
			t.Errorf("%s was admitted on %+v, want %s", project.ID, base, project.Repo)
		}
		if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
			image, found, err := tx.GetProjectImageByRef(t.Context(), admission.ImageRef)
			if err != nil {
				return err
			}
			if !found || image.Repository != project.Repo || image.CommitSHA != admission.Base.BaseSHA ||
				image.RecipeDigest != verify.RecipeDigest(project.Recipe) {
				t.Errorf("%s ran in %+v, want its own image at its own base and recipe", project.ID, image)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func scenarioPullRequest(t *testing.T, attention *signet.Service, task domain.TaskID, run domain.RunID) domain.PRReference {
	t.Helper()
	opened, found := findScenarioPullRequest(t, attention, task, run)
	if !found {
		timeline, err := attention.GetTaskTimeline(t.Context(), task)
		t.Fatalf("run %s opened no pull request; events: %+v (%v)", run, timeline.Events, err)
	}
	return opened
}

func findScenarioPullRequest(
	t *testing.T, attention *signet.Service, task domain.TaskID, run domain.RunID,
) (domain.PRReference, bool) {
	t.Helper()
	timeline, err := attention.GetTaskTimeline(t.Context(), task)
	if err != nil {
		t.Fatalf("task timeline: %v", err)
	}
	for _, event := range timeline.Events {
		if event.Kind == domain.TaskEventPROpened && event.RunID != nil && *event.RunID == run && event.PRReference != nil {
			return *event.PRReference, true
		}
	}
	return domain.PRReference{}, false
}

func TestScenarioQuotaMoveMovesTheParkedTask(t *testing.T) {
	t.Parallel()
	quota := daemoncompose.QuotaMoveScenario()
	cfg := scenarioConfig(t, &quota)
	h := startDaemon(t, cfg)
	submitted := submitAndApproveScenario(t, h, cfg)

	first := waitForScenarioRun(t, h.Store, submitted.RunID)
	parked, err := engine.ProductionAttemptRunID(first.CampaignID, 2)
	if err != nil {
		t.Fatal(err)
	}
	hold := waitForScenarioHold(t, h.Store, parked)
	window := hold.QuotaWindow
	if hold.Reason != domain.HoldQuotaWindowExhausted || window == nil || window.Window != quota.QuotaRefusal.Window {
		t.Fatalf("parked hold = %+v, want quota_window_exhausted on the refused window", hold)
	}
	target := otherSubscription(t, quota, window.Pool)
	offer := domain.AlternateAgentOffer{
		Enrollment: target.Enrollment.ID, Pool: target.Identity.EffectiveUsagePool(),
		Harness: domain.HarnessClientClaudeCode, Model: daemoncompose.ScenarioWriterModel,
		Qualification: domain.AlternateAgentDifferentPool,
	}
	if !slices.Contains(window.AlternateAgents, offer) {
		t.Fatalf("parked hold offers %+v, want %+v among them", window.AlternateAgents, offer)
	}

	if _, err := h.Attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: "move-scenario", DeviceID: "device-scenario", Kind: domain.CommandKindMoveParkedTask,
		MoveParkedTask: signet.MoveParkedTaskPayload{
			TaskID: submitted.TaskID, Choice: &signet.AlternateAgentChoice{EnrollmentID: target.Enrollment.ID},
		},
	}); err != nil {
		t.Fatalf("move_parked_task: %v", err)
	}

	assertScenarioPublished(t, h.Attention, submitted.TaskID, parked)
	assertStartedBeforeReset(t, h.Attention, submitted.TaskID, parked, window.ResetsAt)
	timeline, err := h.Attention.GetTaskTimeline(t.Context(), submitted.TaskID)
	if err != nil {
		t.Fatalf("task timeline: %v", err)
	}
	var moved *domain.TaskEventTaskLine
	for _, event := range timeline.Events {
		if line := event.Line; line != nil && line.Source == domain.TaskLineSourceAlternateAgentMove &&
			line.Role == domain.RoleImplementer && line.Selection != nil &&
			line.Selection.EnrollmentID == target.Enrollment.ID {
			moved = line
		}
	}
	if moved == nil {
		t.Fatalf("task timeline shows no move of the implementer to %s; events: %+v", target.Enrollment.ID, timeline.Events)
	}
	admission := scenarioAdmission(t, h.Store, parked)
	if binding := admission.AgentBinding; binding == nil || binding.EnrollmentID != target.Enrollment.ID ||
		binding.SelectionSource != domain.AgentSelectionSourceTaskLine {
		t.Fatalf("parked attempt admission binds %+v, want %s selected by its task line", binding, target.Enrollment.ID)
	}
	assertScenarioLineupServed(t, h.Attention, quota, target.Enrollment.ID)
	if err := h.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestScenarioQuotaNoResetRaisesTheAlternateAgentCard(t *testing.T) {
	t.Parallel()
	quota := daemoncompose.QuotaNoResetScenario()
	cfg := scenarioConfig(t, &quota)
	h := startDaemon(t, cfg)
	submitted := submitAndApproveScenario(t, h, cfg)

	failed := scenarioInvocation(t, h.Store, submitted.RunID)
	card := waitForScenarioItem(t, h.Attention, domain.ExecutionFailureItemID(failed))
	item := card.Item
	if item.Type != domain.AttentionExecutionFailure || item.ExecutionFailure == nil ||
		item.ExecutionFailure.Cause != domain.FailureCauseQuota {
		t.Fatalf("failure card = %+v, want an execution_failure with cause quota", item)
	}
	for _, action := range []domain.Action{domain.ActionRetryWithAlternateAgent, domain.ActionStop} {
		if !item.Offers(action) {
			t.Fatalf("failure card requests %v, want %s among them", item.RequestedDecision, action)
		}
	}
	refused := scenarioAdmission(t, h.Store, submitted.RunID)
	if refused.AuthIdentityID == nil {
		t.Fatalf("refused admission %+v names no identity", refused)
	}
	target := otherSubscription(t, quota, identityPool(t, h.Store, *refused.AuthIdentityID))
	offer := domain.AlternateAgentOffer{
		Enrollment: target.Enrollment.ID, Pool: target.Identity.EffectiveUsagePool(),
		Harness: domain.HarnessClientClaudeCode, Model: daemoncompose.ScenarioWriterModel,
		Qualification: domain.AlternateAgentDifferentPool,
	}
	if !slices.Contains(item.AlternateAgents, offer) {
		t.Fatalf("failure card offers %+v, want %+v among them", item.AlternateAgents, offer)
	}
	retry, err := engine.ProductionAttemptRunID(waitForScenarioRun(t, h.Store, submitted.RunID).CampaignID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		if _, found, err := tx.GetRunHold(t.Context(), submitted.RunID); err != nil || found {
			t.Errorf("refused run hold: found %v, err %v; want none", found, err)
		}
		if _, err := tx.GetRun(t.Context(), retry); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("attempt 2 before the decision: err %v, want not found (nothing parks)", err)
		}
		for _, subscription := range quota.Subscriptions() {
			record, err := tx.GetPoolUsageObservation(t.Context(), subscription.Identity.EffectiveUsagePool())
			if err != nil {
				return err
			}
			shown := slices.ContainsFunc(record.Windows, func(reading domain.WindowReading) bool {
				return reading.Window == quota.QuotaRefusal.Window && reading.Status == domain.WindowStatusAllowed &&
					reading.ResetsAt == nil
			})
			if !shown {
				t.Errorf("pool %s readings %+v, want an allowed %s reading with no reset to show beside the card",
					record.Pool, record.Windows, quota.QuotaRefusal.Window)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := h.Attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: "retry-scenario", DeviceID: "device-scenario", ExpectedEntityVersion: card.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, Action: domain.ActionRetryWithAlternateAgent, ItemVersion: item.ItemVersion,
			AlternateAgentChoice: &signet.AlternateAgentChoice{EnrollmentID: target.Enrollment.ID},
		},
	}); err != nil {
		t.Fatalf("retry_with_alternate_agent: %v", err)
	}

	assertScenarioPublished(t, h.Attention, submitted.TaskID, retry)
	admission := scenarioAdmission(t, h.Store, retry)
	if binding := admission.AgentBinding; binding == nil || binding.EnrollmentID != target.Enrollment.ID ||
		binding.SelectionSource != domain.AgentSelectionSourceCard {
		t.Fatalf("retry admission binds %+v, want %s selected by the card", binding, target.Enrollment.ID)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func assertScenarioLineupServed(t *testing.T, attention *signet.Service, sc daemoncompose.Scenario, second domain.ClientEnrollmentID) {
	t.Helper()
	snapshot, err := attention.Bootstrap(t.Context())
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	catalog := snapshot.AgentCatalog
	listed := slices.ContainsFunc(catalog.Enrollments, func(enrollment signet.AgentCatalogEnrollment) bool {
		return enrollment.EnrollmentID == second
	})
	if catalog.LineupRevision == nil || len(catalog.Lineup) == 0 || !listed {
		t.Fatalf("agent catalog = %+v, want the scenario lineup and enrollment %s", catalog, second)
	}
	if snapshot.RoutingPolicy == nil {
		t.Fatal("bootstrap carries no routing policy, want the scenario's")
	}
	revision := snapshot.RoutingPolicy.Policy.Revision
	var order []domain.ClientEnrollmentID
	for _, subscription := range slices.Backward(sc.Subscriptions()) {
		order = append(order, subscription.Enrollment.ID)
	}
	if _, err := attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: "route-scenario", DeviceID: "device-scenario", Kind: domain.CommandKindSetRoutingPolicy,
		SetRoutingPolicy: signet.SetRoutingPolicyPayload{
			Roles:            []signet.RoutingPolicyRoleInput{{Role: domain.RoleImplementer, Enrollments: order}},
			ExpectedRevision: &revision,
		},
	}); err != nil {
		t.Fatalf("set_routing_policy: %v", err)
	}
}

func otherSubscription(t *testing.T, sc daemoncompose.Scenario, refused domain.UsagePoolID) daemoncompose.ScenarioSubscription {
	t.Helper()
	for _, subscription := range sc.Subscriptions() {
		if subscription.Identity.EffectiveUsagePool() != refused {
			return subscription
		}
	}
	t.Fatalf("scenario %s has no subscription off pool %s", sc.Name, refused)
	return daemoncompose.ScenarioSubscription{}
}

func identityPool(t *testing.T, st *store.Store, id domain.AuthIdentityID) domain.UsagePoolID {
	t.Helper()
	var pool domain.UsagePoolID
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		identity, err := tx.GetAuthIdentity(t.Context(), id)
		pool = identity.EffectiveUsagePool()
		return err
	}); err != nil {
		t.Fatalf("read identity %s: %v", id, err)
	}
	return pool
}

func scenarioInvocation(t *testing.T, st *store.Store, id domain.RunID) domain.InvocationID {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		for _, stage := range waitForScenarioRun(t, st, id).Stages {
			for _, attempt := range stage.Attempts {
				return attempt.InvocationID
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s started no invocation within %s", id, scenarioWaitBound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func scenarioAdmission(t *testing.T, st *store.Store, id domain.RunID) domain.ExecutionAdmission {
	t.Helper()
	invocation := scenarioInvocation(t, st, id)
	var admission domain.ExecutionAdmission
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(t.Context(), invocation)
		return err
	}); err != nil {
		t.Fatalf("read admission of %s: %v", invocation, err)
	}
	return admission
}

func assertStartedBeforeReset(t *testing.T, attention *signet.Service, task domain.TaskID, run domain.RunID, resetsAt *time.Time) {
	t.Helper()
	if resetsAt == nil {
		t.Fatal("parked hold carries no reset")
	}
	timeline, err := attention.GetTaskTimeline(t.Context(), task)
	if err != nil {
		t.Fatalf("task timeline: %v", err)
	}
	for _, event := range timeline.Events {
		if event.RunID == nil || *event.RunID != run ||
			event.Milestone == nil || event.Milestone.Kind != domain.MilestoneInvocationStarted {
			continue
		}
		if started := event.Milestone.RecordedAt; !started.Before(*resetsAt) {
			t.Fatalf("run %s started at %s, not before the refusal's reset at %s: the reset, not the allowed reading, may have released the park",
				run, started.Format(time.RFC3339Nano), resetsAt.Format(time.RFC3339Nano))
		}
		return
	}
	t.Fatalf("run %s recorded no %s milestone; events: %+v", run, domain.MilestoneInvocationStarted, timeline.Events)
}

func scenarioConfig(t *testing.T, played *daemoncompose.Scenario) config {
	t.Helper()
	return config{
		DBPath: filepath.Join(t.TempDir(), "freeside.db"), ListenAddr: "127.0.0.1:0",
		Environment: environmentEphemeral, Scenario: played,
		ReconcileInterval: 10 * time.Millisecond, SchedulerInterval: 50 * time.Millisecond,
	}
}

func submitAndApproveScenario(t *testing.T, h *daemon, cfg config) submitResult {
	t.Helper()
	submitted := submitScenario(t, h, cfg)
	approveScenarioSpecification(t, h, submitted.RunID)
	return submitted
}

func submitScenario(t *testing.T, h *daemon, cfg config) submitResult {
	t.Helper()
	submitted := submitScenarioProject(t, cfg, cfg.Scenario.Projects()[0])
	recordScenarioDevice(t, h)
	return submitted
}

func submitScenarioProject(t *testing.T, cfg config, project daemoncompose.ScenarioProject) submitResult {
	t.Helper()
	inputs := project.Dir(filepath.Join(filepath.Dir(cfg.DBPath), "scenario"))
	submitted, err := runSubmitCommand(t.Context(), submitCommandConfig{
		DBPath: cfg.DBPath, TaskPath: filepath.Join(inputs, "task.md"),
		PolicyPath: filepath.Join(inputs, "policy.json"), PublicationPath: filepath.Join(inputs, "publication.json"),
		WorkUnitPath: filepath.Join(inputs, "work-unit.json"), ProjectID: project.ID,
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	return submitted
}

func recordScenarioDevice(t *testing.T, h *daemon) {
	t.Helper()
	if err := h.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: "device-scenario", DisplayName: "Scenario approver",
			Status: domain.DeviceActive, PairedAt: time.Now().UTC(),
		})
	}); err != nil {
		t.Fatalf("put device: %v", err)
	}
}

func approveScenarioSpecification(t *testing.T, h *daemon, run domain.RunID) {
	t.Helper()
	approveScenarioSpecificationItem(t, h, run, scenarioSpecApprovalItem(run))
}

func approveScenarioSpecificationItem(t *testing.T, h *daemon, run domain.RunID, item domain.ItemID) {
	t.Helper()
	approval := waitForScenarioItem(t, h.Attention, item)
	if _, err := h.Attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: "approve-scenario-" + string(run), DeviceID: "device-scenario", ExpectedEntityVersion: approval.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: approval.Item.ID, Action: domain.ActionApprove,
			ItemVersion: approval.Item.ItemVersion, ArtifactDigests: approval.Item.ArtifactDigests,
		},
	}); err != nil {
		t.Fatalf("approve specification: %v", err)
	}
}

func scenarioSpecApprovalItem(run domain.RunID) domain.ItemID {
	return domain.ItemID("spec-approval-" + string(run) + "-1")
}

func waitForScenarioRun(t *testing.T, st *store.Store, id domain.RunID) domain.Run {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		var run domain.Run
		err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			run, err = tx.GetRun(t.Context(), id)
			return err
		})
		if err == nil {
			return run
		}
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("read run %s: %v", id, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s did not appear within %s", id, scenarioWaitBound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForScenarioHold(t *testing.T, st *store.Store, run domain.RunID) domain.RunHoldObservation {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		var (
			hold  domain.RunHoldObservation
			found bool
		)
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			hold, found, err = tx.GetRunHold(t.Context(), run)
			return err
		}); err != nil {
			t.Fatalf("read hold on %s: %v", run, err)
		}
		if found {
			return hold
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s recorded no hold within %s", run, scenarioWaitBound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func recordScenarioAllowedReading(t *testing.T, st *store.Store, pool domain.UsagePoolID, window string) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		at := time.Now().UTC()
		record, err := tx.GetPoolUsageObservation(ctx, pool)
		if err != nil {
			return err
		}
		generation, err := tx.CurrentEnrollmentGeneration(ctx, record.Collector)
		if err != nil {
			return err
		}
		reset := at.Add(time.Hour)
		record.LastAttempt = &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: at}
		record.Windows = []domain.WindowReading{{
			Window: window, EnrollmentID: record.Collector, Generation: generation.Ordinal,
			Status: domain.WindowStatusAllowed, ResetsAt: &reset, ObservedAt: at,
		}}
		return tx.RecordPoolUsageObservation(ctx, record, at)
	}); err != nil {
		t.Fatalf("record allowed reading: %v", err)
	}
}

func assertScenarioPublished(t *testing.T, attention *signet.Service, task domain.TaskID, run domain.RunID) {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		timeline, err := attention.GetTaskTimeline(t.Context(), task)
		if err != nil {
			t.Fatalf("task timeline: %v", err)
		}
		var terminal *domain.ObservedInvocationStatus
		var pr *int
		var verdict domain.ReadinessVerdictClass
		for _, event := range timeline.Events {
			if event.RunID == nil || *event.RunID != run {
				continue
			}
			switch {
			case event.Milestone != nil && event.Milestone.Kind == domain.MilestoneTerminalRecorded:
				terminal = event.Milestone.Terminal
			case event.Kind == domain.TaskEventPROpened:
				pr = event.PRNumber
			case event.Kind == domain.TaskEventVerificationRecorded && event.Verification != nil:
				verdict = event.Verification.Class
			}
		}
		if terminal != nil {
			if *terminal != domain.ObservedStatusCompleted || pr == nil || verdict != domain.ReadinessReadyClean {
				t.Fatalf("run %s: terminal %q, pull request %v, verdict %q; want completed, opened, ready_clean",
					run, *terminal, pr, verdict)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s recorded no terminal within %s; events: %+v", run, scenarioWaitBound, timeline.Events)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForScenarioItem(t *testing.T, attention *signet.Service, id domain.ItemID) signet.AttentionItemSnapshot {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		item, err := attention.GetAttentionItem(t.Context(), id)
		if err == nil {
			return item
		}
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("get item %q: %v", id, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("item %q did not appear within %s", id, scenarioWaitBound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
