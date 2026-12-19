package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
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
	submissions := inspect[availabilityOutput](t, t.Context(), "availability", "-db", cfg.DBPath, "-period", "1h").Submissions
	if submissions.Total != 1 || submissions.Ready != 1 || submissions.Tasks[0].TaskID != submitted.TaskID ||
		submissions.Tasks[0].FirstAdmittedAt == nil {
		t.Fatalf("availability submissions = %+v, want the published task ready with its first admission", submissions)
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

func TestScenarioLiveWriterStreamsAndTakesSteering(t *testing.T) {
	t.Parallel()
	live := daemoncompose.LiveWriterScenario()
	cfg := scenarioConfig(t, &live)
	h := startDaemon(t, cfg)
	submitted := submitAndApproveScenario(t, h, cfg)

	implementer := waitForScenarioImplementer(t, h.Store, submitted.RunID)
	if implementer.Backend != string(domain.BackendCordonedHostProcess) || implementer.Host() != domain.DaemonHostID {
		t.Fatalf("implementer admitted on %q at host %q, want %q at %q",
			implementer.Backend, implementer.Host(), domain.BackendCordonedHostProcess, domain.DaemonHostID)
	}
	var admissions []domain.ExecutionAdmission
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admissions, err = tx.ListTaskExecutionAdmissionRecords(t.Context(), submitted.TaskID)
		return err
	}); err != nil {
		t.Fatalf("read task admissions: %v", err)
	}
	for _, admission := range admissions {
		if admission.InvocationID != implementer.InvocationID &&
			admission.Backend != string(domain.BackendFreshVMReadOnlyVolumeHandoff) {
			t.Fatalf("specifier %s admitted on %q, want %q",
				admission.InvocationID, admission.Backend, domain.BackendFreshVMReadOnlyVolumeHandoff)
		}
	}
	if len(admissions) != 2 {
		t.Fatalf("task admitted %d invocations, want the specifier and the implementer", len(admissions))
	}
	invocation := implementer.InvocationID

	streamed := waitForLiveRecords(t, h.Attention, submitted.RunID, invocation, 0)
	if string(streamed.Records) != daemoncompose.ScenarioLiveWriterScript {
		t.Fatalf("live records = %q, want the scenario's script", streamed.Records)
	}
	steer := func(command string) domain.OperatorMessage {
		t.Helper()
		m, err := h.Attention.SendOperatorMessage(t.Context(), domain.OperatorMessageRequest{
			CommandID: command, Sender: "cli:scenario", RunID: submitted.RunID, InvocationID: invocation,
			Text: "Mention that the repository holds nothing else.",
		})
		if err != nil {
			t.Fatalf("send %s: %v", command, err)
		}
		return m
	}
	if m := steer("steer-live-writer"); m.State != domain.OperatorMessageDelivered || m.Refusal != nil {
		t.Fatalf("steering settled %q with refusal %v, want delivered with none", m.State, m.Refusal)
	}
	acknowledged := waitForLiveRecords(t, h.Attention, submitted.RunID, invocation, streamed.End)
	if string(acknowledged.Records) != daemoncompose.ScenarioLiveWriterAcknowledgment {
		t.Fatalf("records after %d = %q, want only the acknowledgment", streamed.End, acknowledged.Records)
	}

	ready := waitForScenarioItem(t, h.Attention, domain.ItemID("production-ready-"+string(submitted.RunID)))
	if ready.Item.Type != domain.AttentionReadyForFinalReview {
		t.Fatalf("publication item type = %q, want %q", ready.Item.Type, domain.AttentionReadyForFinalReview)
	}
	assertScenarioPublished(t, h.Attention, submitted.TaskID, submitted.RunID)
	late := steer("steer-ended-writer")
	if late.Refusal == nil || *late.Refusal != domain.OperatorMessageRefusalRunEnded {
		t.Fatalf("message after the writer ended settled %q with refusal %v, want %q", late.State,
			late.Refusal, domain.OperatorMessageRefusalRunEnded)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func waitForScenarioImplementer(t *testing.T, st *store.Store, id domain.RunID) domain.ExecutionAdmission {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		for _, stage := range waitForScenarioRun(t, st, id).Stages {
			if role, err := domain.CanonicalStageRole(stage.Name); err != nil || role != domain.StageNameImplementation ||
				len(stage.Attempts) == 0 {
				continue
			}
			var admission domain.ExecutionAdmission
			err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				admission, err = tx.GetExecutionAdmissionRecord(t.Context(), stage.Attempts[0].InvocationID)
				return err
			})
			if err == nil {
				return admission
			}
			if !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("read implementer admission: %v", err)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s admitted no implementer within %s", id, scenarioWaitBound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForLiveRecords(
	t *testing.T, attention *signet.Service, run domain.RunID, invocation domain.InvocationID, after int64,
) signet.LiveTranscript {
	t.Helper()
	deadline := time.Now().Add(scenarioWaitBound)
	for {
		transcript, err := attention.GetInvocationTranscript(t.Context(), run, invocation, after, false)
		if err != nil {
			t.Fatalf("read transcript of %s after %d: %v", invocation, after, err)
		}
		if transcript.Availability == signet.InvocationTranscriptLive && len(transcript.Live.Records) > 0 {
			return *transcript.Live
		}
		if time.Now().After(deadline) {
			t.Fatalf("invocation %s served no live records after %d within %s; last %+v",
				invocation, after, scenarioWaitBound, transcript)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestScenarioTwoProjectsVerifyAtOnce(t *testing.T) {
	t.Parallel()
	two := daemoncompose.TwoProjectsScenario()
	projects := two.Projects()
	waitCtx, stopWaiting := context.WithTimeout(t.Context(), scenarioWaitBound)
	defer stopWaiting()
	var mu sync.Mutex
	verifying := map[string]bool{}
	together := make(chan struct{})
	verifyingCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(verifying)
	}
	two.BeforeVerificationCommand = func(ctx context.Context, repository string) error {
		mu.Lock()
		if !verifying[repository] {
			verifying[repository] = true
			if len(verifying) == len(projects) {
				close(together)
			}
		}
		mu.Unlock()
		select {
		case <-together:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCtx.Done():
			return fmt.Errorf("%d of %d projects' verifications started within %s", verifyingCount(), len(projects), scenarioWaitBound)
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
	select {
	case <-together:
	case <-waitCtx.Done():
		t.Fatalf("%d of %d projects' verifications started within %s, want both running at once",
			verifyingCount(), len(projects), scenarioWaitBound)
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
			image, found, err := tx.GetProjectImageByRef(t.Context(), *admission.ImageRef)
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
	timeline, err := attention.GetTaskTimeline(t.Context(), task)
	if err != nil {
		t.Fatalf("task timeline: %v", err)
	}
	for _, event := range timeline.Events {
		if event.Kind == domain.TaskEventPROpened && event.RunID != nil && *event.RunID == run && event.PRReference != nil {
			return *event.PRReference
		}
	}
	t.Fatalf("run %s opened no pull request; events: %+v", run, timeline.Events)
	return domain.PRReference{}
}

func scenarioAdmission(t *testing.T, st *store.Store, id domain.RunID) domain.ExecutionAdmission {
	t.Helper()
	for _, stage := range waitForScenarioRun(t, st, id).Stages {
		if len(stage.Attempts) == 0 {
			continue
		}
		invocation := stage.Attempts[0].InvocationID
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
	t.Fatalf("run %s started no invocation", id)
	return domain.ExecutionAdmission{}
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
			Scope: domain.DeviceScopeOperator,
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
