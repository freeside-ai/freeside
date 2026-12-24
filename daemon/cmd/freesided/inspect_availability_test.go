package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/observe/availability"
	"github.com/freeside-ai/freeside/daemon/internal/observe/causecount"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestInspectAvailabilityRunningMatchesStoppedAndRefusesBadInputs(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	h := startDaemon(t, config{DBPath: dbPath, ListenAddr: "127.0.0.1:0", Environment: environmentEphemeral})
	closed := false
	t.Cleanup(func() {
		if !closed {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	ctx := t.Context()
	base := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	seedAvailabilityOutage(t, h.Store, base)
	window := []string{"availability", "-db", dbPath, "-period", "2h", "-end", base.Add(time.Hour).Format(time.RFC3339)}

	socketOnlyCtx := context.WithValue(ctx, directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("inspect opened the database a daemon holds")
		}))
	served := inspect[availabilityOutput](t, socketOnlyCtx, window...)
	again := inspect[availabilityOutput](t, socketOnlyCtx, window...)
	if served.Version != availabilityVersion || again.AsOfRevision != served.AsOfRevision {
		t.Fatalf("served = %s at revision %d then %d, want an unchanged store", served.Version,
			served.AsOfRevision, again.AsOfRevision)
	}
	global := slices.IndexFunc(served.Incidents, func(i availability.Incident) bool { return i.ID == "outage" })
	host := slices.IndexFunc(served.Incidents, func(i availability.Incident) bool { return i.Scope == availability.ScopeHost })
	if global < 0 || served.Incidents[global].Outcome != availability.OutcomeOperatorRepair ||
		served.Interventions.RepairActions != 1 || served.Interventions.Per100Submissions != nil {
		t.Fatalf("served report = %+v, want the outage repaired by one settings change and no rate", served.Report)
	}
	if host < 0 || *served.Incidents[host].Host != "studio" || served.Downtime.UnavailableSeconds != 20*60 {
		t.Fatalf("served report = %+v, want studio host-scoped and 20 global minutes outside planned time", served.Report)
	}
	if excluded := served.Downtime.Excluded; excluded.UpdateDrainSeconds != 6*60 || excluded.OperatorStopSeconds != 4*60 {
		t.Fatalf("excluded = %+v, want the stored 6-minute drain and 4-minute stop", excluded)
	}

	for _, args := range [][]string{
		{"availability", "-db", dbPath, "-period", "0s"},
		{"availability", "-db", dbPath, "-end", "yesterday"},
	} {
		if err := runInspectCommand(socketOnlyCtx, args, io.Discard, io.Discard); !errors.Is(err, observe.ErrUsage) {
			t.Fatalf("inspect %v err = %v, want ErrUsage", args, err)
		}
	}
	access, err := openStoreOrControl(dbPath)
	if err != nil || access.client == nil {
		t.Fatalf("open control client: %v", err)
	}
	for _, query := range []url.Values{{"period": {"forever"}}, {"end": {"a", "b"}}} {
		var unused json.RawMessage
		if err := access.client.get(ctx, "/availability", query, &unused); !errors.Is(err, observe.ErrUsage) {
			t.Fatalf("control route %v err = %v, want ErrUsage", query, err)
		}
	}
	access.client.Close()

	if err := h.Store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.OperatorConfigurationTimes(ctx)
		if err == nil && !slices.Equal(got, []time.Time{base.Add(20 * time.Minute)}) {
			t.Errorf("operator configuration times = %v, want the project settings write", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	direct := inspect[availabilityOutput](t, ctx, window...)
	served.AsOf, direct.AsOf = time.Time{}, time.Time{}
	servedBytes, _ := json.Marshal(served)
	directBytes, _ := json.Marshal(direct)
	if !bytes.Equal(servedBytes, directBytes) {
		t.Fatalf("running and stopped reads differ:\nserved: %s\ndirect: %s", servedBytes, directBytes)
	}
}

func seedAvailabilityOutage(t *testing.T, st *store.Store, base time.Time) {
	t.Helper()
	ctx := t.Context()
	stopAndResume := func(tx *store.WriteTx) error {
		for _, stop := range []struct {
			state  domain.UnattendedOperationState
			action domain.Action
			minute time.Duration
		}{{domain.UnattendedStopped, domain.ActionStopUnattended, 12}, {domain.UnattendedResumed, domain.ActionResumeUnattended, 16}} {
			command, err := domain.NewCommand(domain.CommandInput{
				CommandID: string(stop.action), DeviceID: "device-1", ItemID: "outage", ItemVersion: 1, Action: stop.action,
			})
			if err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return err
			}
			if err := tx.RecordUnattendedOperationTransition(ctx, domain.UnattendedOperationTransition{
				State: stop.state, CommandID: &command.CommandID, OccurredAt: base.Add(stop.minute * time.Minute),
			}); err != nil {
				return err
			}
		}
		return nil
	}
	health := func(tx *store.WriteTx, id, code string, posture domain.HealthPosture, from, until time.Time,
		whileOpen func(*store.WriteTx) error,
	) error {
		subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
		names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
		if err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(id), ProjectID: "project-system", Subject: subject,
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
			Reason:            "A fixture outage.",
			RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionStopUnattended, domain.ActionResumeUnattended},
			HealthDiagnostic:  &domain.HealthDiagnostic{Code: code, Impairs: domain.ImpairedCapabilityUnattendedAdmission},
			DisplayNames:      names, ItemVersion: 1,
			InterruptionClass: domain.InterruptionExceptional,
			CreatedAt:         &from, Posture: &posture, Status: domain.StatusOpen,
		}, nil)
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := whileOpen(tx); err != nil {
			return err
		}
		item, err = item.ConcludeByDaemon(domain.ConcludedByDaemon, until, "The fixture cleared.", nil)
		if err != nil {
			return err
		}
		item.ItemVersion++
		return tx.PutAttentionItem(ctx, item)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := health(tx, "outage", "host_check_failed", domain.HealthPostureBlocking,
			base, base.Add(30*time.Minute), stopAndResume); err != nil {
			return err
		}
		if err := health(tx, "execution-host-trouble-unreachable-studio-3", "execution_host_unreachable",
			domain.HealthPostureAdvisory, base, base.Add(10*time.Minute), func(*store.WriteTx) error { return nil }); err != nil {
			return err
		}
		if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
			Section: domain.InstanceSectionCordonedLaunches, Value: json.RawMessage(`{"max_concurrent":2}`),
			SetBy: "cli:operator",
		}, base.Add(10*time.Minute)); err != nil {
			return err
		}
		_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: "project-1", Section: domain.ProjectSectionExecutionMode,
			Value: json.RawMessage(`"ward"`), SetBy: "cli:operator",
		}, base.Add(20*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State: domain.UpdateDrainDraining, Build: undoDrainBuild, OccurredAt: base.Add(2 * time.Minute),
		}); err != nil {
			return err
		}
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State: domain.UpdateDrainLifted, Build: undoDrainBuild, OccurredAt: base.Add(8 * time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHealthItemsCarryHowTheyEndAndWhatTheyImpair(t *testing.T) {
	t.Parallel()
	for id, want := range map[domain.ItemID]bool{
		daemoncompose.ExecutionConfigurationItemPrefix + "4": true, "system-health-workspace-handoff-4": false,
	} {
		item := domain.AttentionItem{ID: id, CreatedAt: new(time.Time)}
		if got := availabilityHealthItem(item).EndsOnlyAtStart; got != want {
			t.Errorf("%s: ends only at a start = %t, want %t", id, got, want)
		}
	}
	for diagnostic, want := range map[domain.HealthDiagnostic]bool{
		{Code: "project_not_ready", Impairs: domain.ImpairedCapabilityUnattendedAdmission}:      true,
		{Code: "remediation_undeliverable", Impairs: domain.ImpairedCapabilityNone}:             false,
		{Code: "credential_integrity", Impairs: domain.ImpairedCapabilityAgentCredential}:       true,
		{Code: "listener_fallback", Impairs: domain.ImpairedCapabilityRunVisibility}:            false,
		{Code: "execution_pause", Impairs: domain.ImpairedCapabilityUnattendedAdmission}:        false,
		{Code: "execution_pause_unused", Impairs: domain.ImpairedCapabilityUnattendedAdmission}: false,
	} {
		item := domain.AttentionItem{
			CreatedAt: new(time.Time), Posture: new(domain.HealthPostureAdvisory),
			HealthDiagnostic: &diagnostic,
		}
		if got := availabilityHealthItem(item); got.ImpairsAdmission != want || got.Category != availability.CategoryAdvisory {
			t.Errorf("advisory item %+v = %+v, want impairs admission %t", diagnostic, got, want)
		}
	}
}

func TestOnlyAClosingConditionOnEveryHostIsCapacityLoss(t *testing.T) {
	t.Parallel()
	host := func(id domain.ExecutionHostID, conditions ...domain.ExecutionHostCondition) domain.CordonedLaunchHost {
		return domain.CordonedLaunchHost{HostID: id, Conditions: conditions}
	}
	for name, tc := range map[string]struct {
		hosts []domain.CordonedLaunchHost
		lost  bool
	}{
		"every host full": {hosts: []domain.CordonedLaunchHost{
			host("studio", domain.ExecutionHostCordonedCountFull), host("yew", domain.ExecutionHostMemoryPressure),
		}},
		"one host away, one full": {hosts: []domain.CordonedLaunchHost{
			host("studio", domain.ExecutionHostUnreachable), host("yew", domain.ExecutionHostCordonedCountFull),
		}},
		"every host closed": {hosts: []domain.CordonedLaunchHost{
			host("studio", domain.ExecutionHostUnreachable, domain.ExecutionHostCordonedCountFull),
			host("yew", domain.ExecutionHostLost),
		}, lost: true},
	} {
		if got := everyHostClosed(domain.CordonedLaunchHold{Hosts: tc.hosts}); got != tc.lost {
			t.Errorf("%s: lost = %t, want %t", name, got, tc.lost)
		}
	}
}

func TestAHoldStopsWaitingWhenItsTasksWorkEnds(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	at := func(minute int) *time.Time { out := base.Add(time.Duration(minute) * time.Minute); return &out }
	ended := func(kind domain.TaskLifecycleFactKind, minute int) domain.Task {
		return domain.Task{LifecycleFacts: []domain.TaskLifecycleFact{
			{Kind: domain.TaskLifecycleStarted, RecordedAt: *at(12)}, {Kind: kind, RecordedAt: *at(minute)},
		}}
	}
	for name, tc := range map[string]struct {
		task          domain.Task
		cleared, want *time.Time
	}{
		"still open":              {ended(domain.TaskLifecycleStarted, 13), nil, nil},
		"stopped":                 {domain.Task{Cancellation: &domain.TaskCancellation{RequestedAt: *at(20)}}, nil, at(20)},
		"abandoned":               {ended(domain.TaskLifecycleAbandoned, 20), nil, at(20)},
		"completed":               {ended(domain.TaskLifecycleCompleted, 20), nil, at(20)},
		"marked complete":         {ended(domain.TaskLifecycleOperatorCompleted, 20), nil, at(20)},
		"cleared before the end":  {ended(domain.TaskLifecycleCompleted, 20), at(15), at(15)},
		"held again after an end": {ended(domain.TaskLifecycleAbandoned, 5), nil, nil},
		"cleared after the end":   {ended(domain.TaskLifecycleAbandoned, 20), at(90), at(20)},
	} {
		got := waitEnd(*at(10), tc.cleared, taskWorkEnds(tc.task))
		if (got == nil) != (tc.want == nil) || got != nil && !got.Equal(*tc.want) {
			t.Errorf("%s: wait ends at %v, want %v", name, got, tc.want)
		}
	}
}

func TestAnAbandonedTasksLeftoverHoldsEndAtTheAbandon(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	base := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	abandonedAt := base.Add(time.Hour)
	host := domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{{
		HostID: "host-1", Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostCordonedCountFull}, CordonedCount: &domain.CordonedLaunchCount{Running: 1, Limit: 1},
	}}}
	holds := []domain.RunHoldObservation{
		{RunID: "run-policy", Reason: domain.HoldAdmissionPolicyRefused},
		{RunID: "run-cap", Reason: domain.HoldCordonedLaunchCap, CordonedLaunch: &host},
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, hold := range holds {
			if err := tx.PutRun(ctx, domain.Run{
				ID: hold.RunID, ProjectID: "proj", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
			}); err != nil {
				return err
			}
			run, err := tx.GetRun(ctx, hold.RunID)
			if err != nil {
				return err
			}
			if err := tx.RecordTaskStart(ctx, hold.RunID, base); err != nil {
				return err
			}
			hold.FirstObservedAt, hold.LastObservedAt = base.Add(time.Minute), base.Add(2*time.Minute)
			if err := tx.RecordRunHold(ctx, hold); err != nil {
				return err
			}
			if _, err := tx.AbandonTask(ctx, run.TaskID, abandonedAt); err != nil {
				return err
			}
			if _, _, err := tx.CloseTaskWorkflow(ctx, run.TaskID, 1, abandonedAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		tasks, err := tx.ListTasks(ctx)
		if err != nil {
			return err
		}
		window := causecount.Window{Start: base.Add(24 * time.Hour), End: base.Add(25 * time.Hour)}
		runs, err := readAvailabilityRuns(ctx, tx, window, tasks)
		if err != nil {
			return err
		}
		if len(runs.other) != 1 || runs.other[0].Until == nil || !runs.other[0].Until.Equal(abandonedAt) {
			t.Errorf("policy hold = %+v, want one that ends at the abandon", runs.other)
		}
		if len(runs.capacity) != 1 || runs.capacity[0].Until == nil || !runs.capacity[0].Until.Equal(abandonedAt) {
			t.Errorf("capacity hold = %+v, want one that ends at the abandon", runs.capacity)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnOperatorsStopAndPauseReadAsPlanned(t *testing.T) {
	t.Parallel()
	for _, code := range []string{signet.UnattendedStoppedCode, "rig_lease_present"} {
		notice := domain.AttentionItem{HealthDiagnostic: &domain.HealthDiagnostic{Code: code}}
		if got := availabilityCategory(notice); got != availability.CategoryIntentional {
			t.Errorf("%s notice = %s, want intentional", code, got)
		}
	}
	for name, tc := range map[string]struct {
		value, setBy string
		want         availability.SettingsEffect
	}{
		"requested":                         {`{"state":"requested"}`, "cli:operator", availability.EffectPauseRequested},
		"daemon released the App authority": {`{"state":"released"}`, "daemon:execution-pause", availability.EffectPauseReleased},
		"operator paused again":             {`{"state":"released"}`, "cli:operator", availability.EffectPauseRequested},
		"cleared":                           {"", "cli:operator", availability.EffectPauseEnded},
	} {
		got, err := settingsEffect(domain.InstanceSettingsRevision{
			Section: domain.InstanceSectionExecutionPause, Value: json.RawMessage(tc.value), SetBy: tc.setBy,
		})
		if err != nil || got != tc.want {
			t.Errorf("%s: effect = %s, %v, want %s", name, got, err, tc.want)
		}
	}
}
