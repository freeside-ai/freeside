package signet_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var (
	operatorAt     = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	operatorLineup = domain.TaskLineSelection{EnrollmentID: "line-other/codex_cli", ModelID: "model-lineup", Effort: "high"}
	operatorTree   = agenttree.Tree{Lineup: []agenttree.LineupLine{{
		Key: string(domain.RoleImplementer),
		Selection: domain.LineupSelection{
			Names: domain.AgentSelectionNames{
				Enrollment: string(operatorLineup.EnrollmentID), Model: operatorLineup.ModelID, Effort: operatorLineup.Effort,
			},
			PromptName: "implementer", PromptDigest: domain.Digest("sha256:" + strings.Repeat("b", 64)),
		},
	}}}
	operatorTreeRev = domain.Digest("sha256:" + strings.Repeat("a", 64))
	operatorCatalog = signet.AgentCatalog{
		LineupRevision: &operatorTreeRev,
		Lineup:         []signet.AgentCatalogLineupLine{{Role: domain.RoleImplementer, Selection: operatorLineup}},
	}
	withOperatorCatalog = signet.WithAgentCatalog(func() *signet.AgentCatalog { return &operatorCatalog })
)

type recordingUsageOperator struct {
	refreshed []domain.UsagePoolID
	reassigns []domain.ClientEnrollmentID
	afters    int
	err       error
}

func (o *recordingUsageOperator) RefreshUsage(
	_ context.Context, _ *store.WriteTx, pool domain.UsagePoolID, _ time.Time,
) (func(), error) {
	o.refreshed = append(o.refreshed, pool)
	return func() { o.afters++ }, o.err
}

func (o *recordingUsageOperator) ReassignCollector(
	_ context.Context, _ *store.WriteTx, _ domain.UsagePoolID, collector domain.ClientEnrollmentID, _ time.Time,
) (func(), error) {
	o.reassigns = append(o.reassigns, collector)
	return func() { o.afters++ }, o.err
}

func engineTaskLineChanger(
	ctx context.Context, tx *store.WriteTx, change signet.TaskLineChange, now time.Time,
) (signet.TaskLineChangeOutcome, error) {
	result, err := engine.ChangeTaskLineTx(ctx, tx, engine.ChangeTaskLineRequest{
		TaskID: change.TaskID, Role: change.Role, Selection: change.Selection, Clear: change.Clear, Source: change.Source,
	}, now)
	return signet.TaskLineChangeOutcome{Recorded: result.Recorded, Line: result.Line}, err
}

func engineRoutingPolicySetter(
	ctx context.Context, tx *store.WriteTx, change signet.RoutingPolicyChange, now time.Time,
) (signet.RoutingPolicyOutcome, error) {
	result, err := engine.SetRoutingPolicyTx(ctx, tx, operatorTree, operatorTreeRev, engine.SetRoutingPolicyRequest{
		Roles: change.Roles, DrainFirstAccount: change.DrainFirstAccount, Source: change.Source, SetBy: change.SetBy,
	}, now)
	return signet.RoutingPolicyOutcome{Recorded: result.Recorded, Policy: result.Policy}, err
}

func newOperatorService(t *testing.T, opts ...signet.Option) (*signet.Service, *store.Store, domain.TaskID) {
	t.Helper()
	return newOperatorServiceAt(t, filepath.Join(t.TempDir(), "store.db"), opts...)
}

func newOperatorServiceAt(
	t *testing.T, path string, opts ...signet.Option,
) (*signet.Service, *store.Store, domain.TaskID) {
	t.Helper()
	st := storetest.Open(t, path, store.Options{
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: "device-1", DisplayName: "Test Mac", Status: domain.DeviceActive, PairedAt: operatorAt,
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	seedUsageEnrollment(t, st, operatorAt.Add(-time.Hour))
	seedLineEnrollments(t, st)
	id := seedStopTask(t, st)
	opts = append([]signet.Option{signet.WithClock(func() time.Time { return operatorAt })}, opts...)
	return signet.NewService(st, opts...), st, id
}

func operatorCommand(id string, kind domain.CommandKind) signet.ClientCommand {
	return signet.ClientCommand{CommandID: id, DeviceID: "device-1", Kind: kind}
}

func poolLimitCommand(id string, launches, calls *int) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindSetPoolLimit)
	in.SetPoolLimit = signet.SetPoolLimitPayload{Pool: "pool-a", MaxParallelExecutions: launches, MaxCallsPerSite: calls}
	return in
}

func refreshCommand(id string, pool domain.UsagePoolID) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindRefreshUsage)
	in.RefreshUsage = signet.RefreshUsagePayload{Pool: pool}
	return in
}

func reassignCommand(id string, pool domain.UsagePoolID, enrollment domain.ClientEnrollmentID) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindReassignCollector)
	in.ReassignCollector = signet.ReassignCollectorPayload{Pool: pool, EnrollmentID: enrollment}
	return in
}

func lineCommand(id string, task domain.TaskID, name *string) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindChangeTaskLine)
	in.ChangeTaskLine = signet.ChangeTaskLinePayload{TaskID: task, Role: domain.RoleImplementer}
	if name != nil {
		selection := lineSelectionOf(*name)
		in.ChangeTaskLine.Selection = &selection
	}
	return in
}

func moveCommand(id string, task domain.TaskID, enrollment domain.ClientEnrollmentID) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindMoveParkedTask)
	in.MoveParkedTask = signet.MoveParkedTaskPayload{TaskID: task, Choice: &signet.AlternateAgentChoice{EnrollmentID: enrollment}}
	return in
}

func fakeParkedTaskMover(
	_ context.Context, _ *store.WriteTx, request domain.ParkedTaskMoveRequest, now time.Time,
) (domain.ParkedTaskMoveReceipt, error) {
	selection := &domain.TaskLineSelection{
		EnrollmentID: request.Choice.EnrollmentID,
		ModelID:      cmp.Or(request.Choice.ModelID, "claude-move-test"),
		Effort:       cmp.Or(request.Choice.Effort, "high"),
	}
	record, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: request.TaskID, Role: domain.RoleImplementer, FailedInvocationID: "inv-refused",
		CommandID: request.CommandID, Selection: selection, Pool: "pool-b",
		Qualification: domain.AlternateAgentDifferentPool, RecordedAt: now,
	})
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	line, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: request.TaskID, Role: domain.RoleImplementer, Selection: selection,
		Source: domain.TaskLineSourceAlternateAgentMove, SetBy: string(record.ID),
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 1, Tier: domain.TaskLineSelectionPolicyOrder, Pool: "pool-b",
			RankedBy: []domain.TaskLineRankingReading{},
		},
	}, 1, nil, now)
	if err != nil {
		return domain.ParkedTaskMoveReceipt{}, err
	}
	return domain.ParkedTaskMoveReceipt{ParkedTaskMoveRequest: request, Retry: record, Lines: []domain.TaskLine{line}}, nil
}

const (
	codexPrimary  domain.ClientEnrollmentID = "enrollment-usage-1"
	claudePrimary domain.ClientEnrollmentID = "line-claude-primary/codex_cli"
)

func policyCommand(id string, expected *int, enrollments ...domain.ClientEnrollmentID) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindSetRoutingPolicy)
	in.SetRoutingPolicy = signet.SetRoutingPolicyPayload{
		Roles:            []signet.RoutingPolicyRoleInput{{Role: domain.RoleImplementer, Enrollments: enrollments}},
		ExpectedRevision: expected,
	}
	return in
}

func serverRevision(t *testing.T, st *store.Store) int64 {
	t.Helper()
	state, err := st.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return state.Revision
}

func TestOperatorCommandsAcceptAndReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind            domain.CommandKind
		command, change func(domain.TaskID) signet.ClientCommand
	}{
		{
			domain.CommandKindSetPoolLimit,
			func(domain.TaskID) signet.ClientCommand { return poolLimitCommand("cmd", new(5), nil) },
			func(domain.TaskID) signet.ClientCommand { return poolLimitCommand("cmd", new(5), new(1)) },
		},
		{
			domain.CommandKindRefreshUsage,
			func(domain.TaskID) signet.ClientCommand { return refreshCommand("cmd", "pool-a") },
			func(domain.TaskID) signet.ClientCommand { return refreshCommand("cmd", "pool-idle") },
		},
		{
			domain.CommandKindReassignCollector,
			func(domain.TaskID) signet.ClientCommand {
				return reassignCommand("cmd", "pool-a", "enrollment-usage-1")
			},
			func(domain.TaskID) signet.ClientCommand { return refreshCommand("cmd", "pool-a") },
		},
		{
			domain.CommandKindChangeTaskLine,
			func(id domain.TaskID) signet.ClientCommand { return lineCommand("cmd", id, new("codex-primary")) },
			func(id domain.TaskID) signet.ClientCommand { return lineCommand("cmd", id, nil) },
		},
		{
			domain.CommandKindSetRoutingPolicy,
			func(domain.TaskID) signet.ClientCommand { return policyCommand("cmd", nil, codexPrimary) },
			func(domain.TaskID) signet.ClientCommand { return policyCommand("cmd", nil, claudePrimary) },
		},
		{
			domain.CommandKindSetWorkflowPolicy,
			func(domain.TaskID) signet.ClientCommand {
				return workflowCommand("cmd", domain.WorkflowPolicyScopeGeneral, nil, domain.WorkflowGateIssueComment, new("true"), nil)
			},
			func(domain.TaskID) signet.ClientCommand {
				return workflowCommand("cmd", domain.WorkflowPolicyScopeGeneral, nil, domain.WorkflowGateIssueComment, new("false"), nil)
			},
		},
		{
			domain.CommandKindMoveParkedTask,
			func(id domain.TaskID) signet.ClientCommand { return moveCommand("cmd", id, "move-claude/claude_code") },
			func(id domain.TaskID) signet.ClientCommand { return moveCommand("cmd", id, "other-claude/claude_code") },
		},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			svc, st, id := newOperatorService(t, signet.WithUsageOperator(&recordingUsageOperator{}),
				signet.WithTaskLineChanger(engineTaskLineChanger), signet.WithRoutingPolicySetter(engineRoutingPolicySetter),
				withOperatorCatalog, signet.WithParkedTaskMover(fakeParkedTaskMover),
				signet.WithWorkflowPolicySetter(engineWorkflowPolicySetter))
			before := serverRevision(t, st)
			result, err := svc.Submit(t.Context(), tc.command(id))
			if err != nil {
				t.Fatal(err)
			}
			if result.Receipt == nil || result.Receipt.Kind() != tc.kind || result.Revision != before+1 {
				t.Fatalf("result = %+v at %d, want a %s receipt at %d", result.Receipt, result.Revision, tc.kind, before+1)
			}
			replay, err := svc.Submit(t.Context(), tc.command(id))
			if err != nil || !reflect.DeepEqual(replay, result) {
				t.Fatalf("replay = %+v, %v; want %+v", replay, err, result)
			}
			if _, err := svc.Submit(t.Context(), tc.change(id)); !errors.Is(err, store.ErrImmutableConflict) {
				t.Fatalf("another body under the command_id = %v, want ErrImmutableConflict", err)
			}
			if after := serverRevision(t, st); after != before+1 {
				t.Fatalf("revision %d after replay and conflict, want %d", after, before+1)
			}
		})
	}
}

func TestOperatorCommandsFailClosedWithoutTheirHook(t *testing.T) {
	t.Parallel()
	svc, st, id := newOperatorService(t)
	before := serverRevision(t, st)
	for _, tc := range []struct {
		command signet.ClientCommand
		want    error
	}{
		{refreshCommand("a", "pool-a"), signet.ErrUsageOperationUnavailable},
		{reassignCommand("b", "pool-a", "enrollment-usage-1"), signet.ErrUsageOperationUnavailable},
		{reassignCommand("c", "pool-idle", "enrollment-usage-1"), store.ErrEnrollmentNotOnPool},
		{lineCommand("d", id, new("codex-primary")), signet.ErrOperatorSettingUnavailable},
		{policyCommand("e", nil, codexPrimary), signet.ErrOperatorSettingUnavailable},
	} {
		if _, err := svc.Submit(t.Context(), tc.command); !errors.Is(err, tc.want) {
			t.Errorf("%s %s = %v, want %v", tc.command.Kind, tc.command.CommandID, err, tc.want)
		}
	}
	if serverRevision(t, st) != before {
		t.Fatal("a command without its hook committed")
	}

	if _, err := svc.Submit(t.Context(), stopCommand(t, st, id, "stopped")); err != nil {
		t.Fatal(err)
	}
	for _, command := range []signet.ClientCommand{
		refreshCommand("stopped", "pool-a"), lineCommand("stopped", id, new("codex-primary")),
		policyCommand("stopped", nil, codexPrimary),
	} {
		if _, err := svc.Submit(t.Context(), command); !errors.Is(err, store.ErrImmutableConflict) {
			t.Errorf("%s under a Stop's command_id = %v, want ErrImmutableConflict", command.Kind, err)
		}
	}
}

const pastedRole = "sk-ant-" + "oat01-fixture-not-a-token"

func TestOperatorCommandsHTTP(t *testing.T) {
	t.Parallel()
	now := operatorAt
	svc, st, id := newOperatorService(t, signet.WithClock(func() time.Time { return now }),
		signet.WithUsageOperator(&recordingUsageOperator{}),
		signet.WithTaskLineChanger(engineTaskLineChanger), signet.WithRoutingPolicySetter(engineRoutingPolicySetter), withOperatorCatalog)
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	post := func(t *testing.T, body string) (int, map[string]any) {
		t.Helper()
		response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader([]byte(body)))
		var decoded map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode %q: %v", response.Body.String(), err)
		}
		return response.Code, decoded
	}
	command := func(commandID, payload string) string {
		return `{"command_id":"` + commandID + `","device_id":"device-1","payload":` + payload + `}`
	}
	initial := serverRevision(t, st)
	for _, fields := range []string{
		`"max_calls_per_site":1`,
		`"pool":"" ,"max_calls_per_site":1`,
		`"pool":"pool-a"`,
		`"pool":"pool-a","max_parallel_executions":0`,
		`"pool":"pool-a","max_parallel_executions":-2`,
		`"pool":"pool-a","max_parallel_executions":1.5`,
		`"pool":"pool-a","max_parallel_executions":9223372036854775808`,
		`"pool":"pool-a","max_calls_per_site":0`,
		`"pool":"pool-a","max_calls_per_site":-1`,
		`"pool":"pool-a","max_calls_per_site":null`,
		`"pool":"pool-a","max_calls_per_site":1.5`,
		`"pool":"pool-a","max_calls_per_site":9223372036854775808`,
		`"pool":"pool-a","max_parallel_executions":4,"max_calls_per_site":null`,
		`"pool":"pool-a","max_parallel_executions":4,"MAX_CALLS_PER_SITE":null`,
		`"pool":"pool-a","Max_Parallel_Executions":null,"max_calls_per_site":4`,
	} {
		if code, body := post(t, command("limit", `{"kind":"set_pool_limit",`+fields+`}`)); code != 400 {
			t.Errorf("%s: %d %v", fields, code, body)
		}
	}
	if code, _ := post(t, command("limit", `{"kind":"set_pool_limit","pool":"unknown","max_calls_per_site":2}`)); code != 404 || serverRevision(t, st) != initial {
		t.Fatal("invalid pool limit requests changed state or returned wrong status", code)
	}
	if code, body := post(t, command("limit", `{"kind":"set_pool_limit","pool":"pool-a","max_calls_per_site":9223372036854775807,"max_parallel_executions":5}`)); code != 200 {
		t.Fatalf("set both limits: %d %v", code, body)
	}
	task := string(id)

	const disabled, unserved domain.ClientEnrollmentID = "line-codex-pro/codex_cli", "line-codex-reviewer/codex_cli"
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		identity, err := tx.GetAuthIdentity(t.Context(), "line-codex-pro")
		if err != nil {
			return err
		}
		identity.Enabled = false
		if err := tx.RecordAuthIdentity(t.Context(), identity, operatorAt.Add(time.Minute)); err != nil {
			return err
		}
		return tx.RecordDiscoveredModelCatalog(t.Context(), domain.DiscoveredModelCatalog{
			EnrollmentID: unserved, HarnessBuild: "codex-cli 0.50.0", ObservedAt: operatorAt.Add(-time.Minute),
			Models: []domain.DiscoveredModel{{ID: "model-other", DisplayName: "Other", EffortLevels: []string{"high"}}},
		})
	}); err != nil {
		t.Fatal(err)
	}
	for name, enrollment := range map[string]domain.ClientEnrollmentID{"disabled": disabled, "unserved": unserved} {
		code, body := post(t, command("h-"+name, `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["enrollment-usage-1","`+string(enrollment)+`"]}],"expected_revision":null}`))
		if message, _ := body["message"].(string); code != 400 || !strings.Contains(message, "role implementer enrollment 2") ||
			strings.Contains(fmt.Sprint(body), string(enrollment)) {
			t.Errorf("%s enrollment: %d %v, want 400 by position", name, code, body)
		}
	}

	before := serverRevision(t, st)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"mistyped selection": {command("h1", `{"kind":"change_task_line","task_id":"`+task+`","role":"implementer","selection":7}`), 400},
		"agent name":         {command("h1a", `{"kind":"change_task_line","task_id":"`+task+`","role":"implementer","agent":"codex-primary"}`), 400},
		"missing roles":      {command("h2", `{"kind":"set_routing_policy","expected_revision":null}`), 400},
		"unknown member":     {command("h3", `{"kind":"refresh_usage","pool":"pool-a","force":true}`), 400},
		"envelope version": {`{"command_id":"h4","device_id":"device-1","expected_entity_version":1,` +
			`"payload":{"kind":"refresh_usage","pool":"pool-a"}}`, 400},
		"envelope bindings": {`{"command_id":"h5","device_id":"device-1","expected_bindings":{},` +
			`"payload":{"kind":"refresh_usage","pool":"pool-a"}}`, 400},
		"unknown pool":         {command("h6", `{"kind":"refresh_usage","pool":"pool-missing"}`), 404},
		"unknown task":         {command("h7", `{"kind":"change_task_line","task_id":"task-missing","role":"implementer","selection":null}`), 404},
		"foreign enrollment":   {command("h8", `{"kind":"reassign_collector","pool":"pool-idle","enrollment_id":"enrollment-usage-1"}`), 400},
		"unknown enrollment":   {command("h9", `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["`+pastedRole+`"]}],"expected_revision":null}`), 400},
		"repeated enrollment":  {command("h10", `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["enrollment-usage-1","enrollment-usage-1"]}],"expected_revision":null}`), 400},
		"ineligible line role": {command("h11", `{"kind":"change_task_line","task_id":"`+task+`","role":"verifier","selection":{"enrollment_id":"line-codex-primary/codex_cli","model_id":"model-codex-primary","effort":"high"}}`), 400},
		"agents member":        {command("h12", `{"kind":"set_routing_policy","roles":[{"role":"implementer","agents":["codex-primary"]}],"expected_revision":null}`), 400},
		"pasted role":          {command("h13", `{"kind":"set_routing_policy","roles":[{"role":"`+pastedRole+`","enrollments":["enrollment-usage-1"]}],"expected_revision":null}`), 400},
		"pasted role repeat":   {command("h14", `{"kind":"set_routing_policy","roles":[{"role":"`+pastedRole+`","enrollments":["enrollment-usage-1","enrollment-usage-1"]}],"expected_revision":null}`), 400},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := post(t, tc.body)
			if code != tc.want {
				t.Fatalf("status %d want %d: %v", code, tc.want, body)
			}
			if strings.Contains(fmt.Sprint(body), pastedRole) {
				t.Fatalf("refusal repeats the request's role: %v", body)
			}
		})
	}
	if serverRevision(t, st) != before {
		t.Fatal("a refused request committed")
	}

	code, body := post(t, command("h-line", `{"kind":"change_task_line","task_id":"`+task+`","role":"implementer","selection":{"enrollment_id":"line-codex-primary/codex_cli","model_id":"model-codex-primary","effort":"high"}}`))
	record, _ := body["record"].(map[string]any)
	line, _ := record["line"].(map[string]any)
	selection, _ := line["selection"].(map[string]any)
	if code != 200 || record["kind"] != "change_task_line" || record["recorded"] != true || record["device_id"] != "device-1" ||
		line["agent"] != nil || selection["model_id"] != "model-codex-primary" || line["source"] != "client_line_change" ||
		body["revision"] != float64(before+1) {
		t.Fatalf("line change: %d %v", code, body)
	}
	code, body = post(t, command("h-clear", `{"kind":"change_task_line","task_id":"`+task+`","role":"implementer"}`))
	if record, _ := body["record"].(map[string]any); code != 200 || record["selection"] != nil || record["line"] != nil {
		t.Fatalf("line clear: %d %v", code, body)
	}
	code, body = post(t, command("h-policy", `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["enrollment-usage-1"]}]}`))
	if record, _ := body["record"].(map[string]any); code != 200 || record["kind"] != "set_routing_policy" || record["expected_revision"] != nil {
		t.Fatalf("policy set: %d %v", code, body)
	}
	code, body = post(t, command("h-stale", `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["line-claude-primary/codex_cli"]}],"expected_revision":null}`))
	if current, _ := body["current_policy"].(map[string]any); code != 409 || body["message"] == "" || current["revision"] != float64(1) {
		t.Fatalf("stale policy: %d %v", code, body)
	}
	code, body = post(t, command("h-drain-first", `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["enrollment-usage-1"]}],"drain_first_account":"pool-a","expected_revision":1}`))
	if record, _ := body["record"].(map[string]any); code != 200 || record["recorded"] != true {
		t.Fatalf("drain-first set: %d %v", code, body)
	} else if policy, _ := record["policy"].(map[string]any); policy["drain_first_account"] != "pool-a" {
		t.Fatalf("drain-first policy: %v", record)
	}
	code, body = post(t, command("h-drain-unknown", `{"kind":"set_routing_policy","roles":[{"role":"implementer","enrollments":["enrollment-usage-1"]}],"drain_first_account":"pool-idle","expected_revision":2}`))
	if code != 400 {
		t.Fatalf("unknown drain-first account: %d %v", code, body)
	}
	code, body = post(t, command("h-refresh", `{"kind":"refresh_usage","pool":"pool-a"}`))
	if record, _ := body["record"].(map[string]any); code != 200 || record["kind"] != "refresh_usage" || record["pool"] != "pool-a" ||
		record["requested_at"] != "2026-01-02T03:04:05Z" {
		t.Fatalf("refresh: %d %v", code, body)
	}
	now = now.Add(time.Second)
	clearCode, clearBody := post(t, command("clear", `{"kind":"set_pool_limit","pool":"pool-a","max_parallel_executions":-1}`))
	if record, _ := clearBody["record"].(map[string]any); clearCode != 200 || record["max_parallel_executions"] != float64(domain.UnlimitedLaunches) {
		t.Fatalf("clear launch cap: %d %v", clearCode, clearBody)
	}

	running := func(context.Context, *store.WriteTx, signet.TaskLineChange, time.Time) (signet.TaskLineChangeOutcome, error) {
		return signet.TaskLineChangeOutcome{}, domain.ErrTaskLineRoleRunning
	}
	runningSvc, _, runningID := newOperatorService(t, signet.WithTaskLineChanger(running))
	response := authenticatedRequest(t, signet.NewHTTPHandler(runningSvc, testAuthorizer), http.MethodPost, "/commands",
		bytes.NewReader([]byte(command("h-running", `{"kind":"change_task_line","task_id":"`+string(runningID)+`","role":"implementer","selection":{"enrollment_id":"line-codex-primary/codex_cli","model_id":"model-codex-primary","effort":"high"}}`))))
	var rejection struct {
		Message         string              `json:"message"`
		Reason          string              `json:"reason"`
		ReplacementTask signet.TaskSnapshot `json:"replacement_task"`
		SyncEpoch       string              `json:"sync_epoch"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rejection); err != nil {
		t.Fatal(err)
	}
	if response.Code != 409 || rejection.Message == "" || rejection.Reason != "role_running" ||
		rejection.ReplacementTask.Task.ID != runningID || rejection.SyncEpoch == "" {
		t.Fatalf("running role: %d %s", response.Code, response.Body.String())
	}
	unwired, _, _ := newOperatorService(t)
	response = authenticatedRequest(t, signet.NewHTTPHandler(unwired, testAuthorizer), http.MethodPost, "/commands",
		bytes.NewReader([]byte(command("h-unwired", `{"kind":"refresh_usage","pool":"pool-a"}`))))
	if response.Code != 400 {
		t.Fatalf("unwired refresh: %d %s", response.Code, response.Body.String())
	}
}

func TestPoolLimitReplayAfterAnotherWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := operatorAt
	svc, st, _ := newOperatorService(t, signet.WithClock(func() time.Time { return now }))
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutDevice(ctx, domain.Device{ID: "second", DisplayName: "Phone", Status: domain.DeviceActive, PairedAt: now, Scope: domain.DeviceScopeOperator}); err != nil {
			return err
		}
		return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{ID: "another", Provider: "openai", AccountBinding: "another", UsagePool: "pool-a", Enabled: true, AuthStoreMutationLease: true}, now.Add(-time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	original := poolLimitCommand("both", new(4), new(3))
	first, err := svc.Submit(ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, err := svc.Submit(ctx, poolLimitCommand("lower", nil, new(2))); err != nil {
		t.Fatal(err)
	}
	noop, err := svc.Submit(ctx, poolLimitCommand("noop", new(4), nil))
	if err != nil || noop.Receipt.PoolLimitChange.Recorded || noop.Receipt.PoolLimitChange.MaxCallsPerSite != 2 {
		t.Fatalf("no-op: %+v %v", noop, err)
	}
	before := serverRevision(t, st)
	original.DeviceID = "second"
	if _, err := svc.Submit(ctx, original); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("different sender: %v", err)
	}
	original.DeviceID = "device-1"
	replay, err := svc.Submit(ctx, original)
	if err != nil || !reflect.DeepEqual(first, replay) || serverRevision(t, st) != before {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	boot, err := svc.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, snapshot := range boot.UsagePools {
		pool := snapshot.Pool
		if pool.ID == "pool-a" {
			found++
			if pool.MaxCallsPerSite != 2 || pool.MaxParallelExecutions != 4 || !reflect.DeepEqual(pool.AuthIdentityIDs, []domain.AuthIdentityID{"another", "auth-usage-1"}) {
				t.Fatalf("shared pool: %+v", pool)
			}
		}
		if pool.ID == "pool-idle" && (pool.AuthIdentityIDs == nil || len(pool.AuthIdentityIDs) != 0) {
			t.Fatalf("empty pool: %+v", pool)
		}
	}
	if found != 1 {
		t.Fatalf("shared pools: %d", found)
	}
	now = now.Add(time.Second)
	clear := poolLimitCommand("clear", new(domain.UnlimitedLaunches), nil)
	cleared, err := svc.Submit(ctx, clear)
	if err != nil || cleared.Receipt.PoolLimitChange.MaxParallelExecutions != domain.UnlimitedLaunches || cleared.Receipt.PoolLimitChange.MaxCallsPerSite != 2 {
		t.Fatalf("clear: %+v %v", cleared, err)
	}
	unchanged := poolLimitCommand("still-clear", new(domain.UnlimitedLaunches), nil)
	saved, err := svc.Submit(ctx, unchanged)
	if err != nil || saved.Receipt.PoolLimitChange.Recorded {
		t.Fatalf("unlimited no-op: %+v %v", saved, err)
	}
	now = now.Add(time.Second)
	if _, err := svc.Submit(ctx, poolLimitCommand("restore", new(3), nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Submit(ctx, poolLimitCommand("clear", new(3), nil)); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("changed request: %v", err)
	}
	if got, err := svc.Submit(ctx, unchanged); err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("no-op replay: %+v %v", got, err)
	}
	if got, err := svc.Submit(ctx, clear); err != nil || !reflect.DeepEqual(got, cleared) {
		t.Fatalf("clear replay: %+v %v", got, err)
	}
}
