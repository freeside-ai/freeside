package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const privateAutomationText = "PRIVATE-automation-sentinel"

type automationOperator struct {
	deny, fail bool
	recorded   int
	targets    []domain.Digest
}

func (op *automationOperator) Authorized(_ context.Context, _ *store.ReadTx, device domain.DeviceID, h domain.AutomationHolder, _ int64, _ domain.Digest, _ domain.AutomationControlAction, _ time.Time) (bool, error) {
	return !op.deny && device == "device-1" && h.Scope.Project == servedProject, nil
}

func (op *automationOperator) Record(_ context.Context, _ *store.InternalTx, _ domain.AutomationControlReceipt, targets []domain.Digest, _ time.Time) error {
	if op.fail {
		return fmt.Errorf("%s: %w", privateAutomationText, domain.ErrAutomationDenied)
	}
	op.recorded++
	op.targets = targets
	return nil
}

func automationCommand(id, epoch string, action domain.AutomationControlAction) signet.ClientCommand {
	in := operatorCommand(id, domain.CommandKindControlAutomation)
	in.ControlAutomation = domain.AutomationControlRequest{
		SyncEpoch: epoch, ProjectID: servedProject, RepositoryID: 12, Role: domain.MergeCleanup, Generation: 2,
		ControlRevision: 2, Action: action,
	}
	return in
}

func automationOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func automationID(t *testing.T, v any) domain.Digest {
	t.Helper()
	d, err := domain.AutomationDigest(v)
	automationOK(t, err)
	return d
}

func seedAutomation(t *testing.T, st *store.Store, role domain.AutomationRole) domain.AutomationSnapshot {
	t.Helper()
	ctx := t.Context()
	d := domain.Digest(contentaddr.Sum([]byte(privateAutomationText)))
	scope := domain.AutomationScope{Project: servedProject, RepositoryID: 12, Role: role}
	h := domain.AutomationHolder{
		Scope: scope, OwnerID: 1, Operator: privateAutomationText, Installation: "machine", Generation: 2,
		AppID: 3, BotID: 4, AppInstallationID: 5,
	}
	c := domain.AutomationControl{Designation: h, Consent: h, Revision: 1, Enabled: true}
	action := domain.EditTracker
	if role == domain.LandApprovedPRs {
		action = domain.MergePR
	}
	g := domain.AutomationGrant{
		Holder: h, Action: action,
		Bounds:    domain.AutomationBounds{Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d, Lineage: d, Capabilities: d, Constructor: 1},
		ValidFrom: operatorAt, ValidUntil: time.Now().UTC().Add(time.Hour), Uses: 3, Cost: 10, Concurrency: 2,
		Attempts: 2, Backoff: time.Minute,
	}
	p := domain.AutomationSnapshot{
		Holder: h, Revision: 1,
		Build: d, Lineage: d, Evaluator: d, Facts: d, Capabilities: d,
		Grants: []domain.AutomationGrantID{domain.AutomationGrantID(automationID(t, g))},
	}
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: servedProject, Repo: "owner/repo", RepositoryID: 12}))
		automationOK(t, tx.SetAutomationControl(ctx, c))
		automationOK(t, tx.RecordAutomationGrant(ctx, g))
		automationOK(t, tx.AcceptAutomationSnapshot(ctx, p))
		return tx.EnrollGuidance(ctx, guidancetest.Policy(t, p, nil))
	}))
	automationOK(t, st.RefreshGuidance(ctx, scope, guidancetest.Fetch("a", privateAutomationText), store.GuidanceUpdate{}))
	automationOK(t, st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		p, err = tx.LastAutomationSnapshot(ctx, scope)
		return err
	}))
	return p
}

func seedAutomationHistory(t *testing.T, st *store.Store, p domain.AutomationSnapshot) {
	t.Helper()
	ctx := t.Context()
	scope := p.Holder.Scope
	head := p.Guidance.Commit
	tip := strings.Repeat("b", 40)
	d := p.Build
	event := domain.AutomationEvent{Scope: scope, ID: "event", PR: 13, Position: 7, At: operatorAt}
	o := domain.AutomationOccurrence{Snapshot: automationID(t, p)}
	if scope.Role == domain.LandApprovedPRs {
		event.Kind = domain.ApprovalObserved
		event.Approval = &domain.AutomationLabelEvent{ActorID: 23, Head: head}
		o.Landing = &domain.LandingArtifact{
			HeadRef: "refs/heads/change", Permission: "admin", BaseRef: "refs/heads/main",
			DeclaredScope: []string{privateAutomationText}, Proof: d,
		}
	} else {
		event.Kind = domain.MergeObserved
		event.Merge = &domain.PullMergeFact{
			Repo: "owner/repo", RepositoryID: 12, PRNumber: 13, State: domain.PullRequestClosed, Merged: true,
			MergeCommitSHA: tip, BaseRef: "refs/heads/main", HeadSHA: head, ObservedAt: operatorAt,
		}
		o.Cleanup = &domain.CleanupArtifact{HeadRepositoryID: 12, HeadRef: "refs/heads/change", ClosingIssues: []int{17}, Proof: d}
	}
	o.Event = event
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		progress := domain.AutomationProgress{Scope: scope, Revision: 1, Cutoff: 3, Through: 3}
		automationOK(t, tx.AdvanceAutomationProgress(ctx, progress))
		progress.Revision++
		progress.Through = 7
		automationOK(t, tx.ObserveAutomation(ctx, event, &progress))
		id, err := tx.BeginAutomation(ctx, o)
		automationOK(t, err)
		automationOK(t, tx.RecordAutomationAdvice(ctx, domain.AutomationAdvice{
			CallID: domain.InvocationID(scope.Role), Occurrence: id, Facts: d, Proposal: privateAutomationText,
			Judgment: privateAutomationText, Usage: 10, WaitUntil: new(operatorAt.Add(time.Hour)),
		}))
		g, err := tx.AutomationGrant(ctx, p.Grants[0])
		automationOK(t, err)
		live := domain.AutomationProof{
			ControlRevision: 2, Designation: p.Holder, Consent: p.Holder, Machine: p.Holder, Bounds: g.Bounds,
			InstalledBuild: d, AdmittedSnapshot: o.Snapshot, Grant: p.Grants[0], Now: operatorAt, Epoch: 1, Fence: 7, Supported: true,
		}
		if o.Landing != nil {
			effect := domain.AutomationEffect{
				Occurrence: id, Head: head, Action: domain.MergePR,
				Merge: &domain.AutomationMerge{BaseRef: o.Landing.BaseRef, Tip: tip},
			}
			automationOK(t, tx.RecordAutomationEffect(ctx, effect))
			key, err := effect.Key()
			automationOK(t, err)
			live.AuthorizedEffect = automationID(t, effect)
			intent, err := tx.StartAutomationAttempt(ctx, key, 1, live)
			automationOK(t, err)
			_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{
				Attempt: automationID(t, intent), Payload: intent.Payload, Observed: operatorAt, Absence: &d,
			})
			automationOK(t, err)
			effect.Merge.Tip = strings.Repeat("c", 40)
			automationOK(t, tx.ReplaceAutomationEffect(ctx, effect, intent.Payload))
			live.AuthorizedEffect = automationID(t, effect)
			live.Now = operatorAt.Add(time.Minute)
			_, err = tx.StartAutomationAttempt(ctx, key, 1, live)
			automationOK(t, err)
			return tx.AppendLandingTransition(ctx, domain.LandingTransition{
				Occurrence: id, Sequence: 1, Predecessor: head, ActorID: 23, Head: head, Tip: tip, TreeChanges: d,
				Verification: d, Review: d, HandBack: &d,
			})
		}
		for _, number := range []int{18, 19} {
			effect := domain.AutomationEffect{
				Occurrence: id, Head: head, Action: domain.EditTracker,
				Tracker: &domain.AutomationTrackerEdit{Number: number, Previous: d, Replacement: automationID(t, "edit")},
			}
			automationOK(t, tx.RecordAutomationEffect(ctx, effect))
			key, err := effect.Key()
			automationOK(t, err)
			live.AuthorizedEffect = automationID(t, effect)
			intent, err := tx.StartAutomationAttempt(ctx, key, 3, live)
			automationOK(t, err)
			if number == 18 {
				_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{
					Attempt: automationID(t, intent), Payload: intent.Payload, Observed: operatorAt,
					Cleanup: &domain.CleanupReceipt{Evidence: d},
				})
				automationOK(t, err)
			}
		}
		automationOK(t, tx.RecordAutomationEffect(ctx, domain.AutomationEffect{
			Occurrence: id, Head: head, Action: domain.RetargetPR,
			Retarget: &domain.AutomationRetarget{Number: 21, Head: tip, OldBaseRef: o.Cleanup.HeadRef, NewBaseRef: event.Merge.BaseRef},
		}))
		host := &domain.AutomationHost{ID: "offline", Account: domain.HostRunAccount{Name: new("agent")}, Checkout: privateAutomationText}
		automationOK(t, tx.RecordAutomationEffect(ctx, domain.AutomationEffect{Occurrence: id, Action: domain.RemoveCheckout, Head: head, Host: host}))
		return tx.RaiseAutomationHold(ctx, domain.AutomationHold{
			Scope: scope, PR: 13, Host: host, Action: domain.RemoveCheckout, Evidence: d,
			NextStep: privateAutomationText,
		})
	}))
}

func readAutomations(t *testing.T, handler http.Handler) signet.AutomationStatus {
	t.Helper()
	response := authenticatedRequest(t, handler, http.MethodGet, "/automations", nil)
	if response.Code != 200 || strings.Contains(response.Body.String(), privateAutomationText) {
		t.Fatalf("automation status: %d %s", response.Code, response.Body.String())
	}
	var result signet.AutomationStatus
	automationOK(t, json.Unmarshal(response.Body.Bytes(), &result))
	return result
}

func TestAutomationEvidenceAndHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc, st, _ := newOperatorService(t, signet.WithServedProjects([]domain.ProjectID{"alias", servedProject, "unbound", "unsupported "}))
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	p := seedAutomation(t, st, domain.MergeCleanup)
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: "unsupported ", RepositoryID: 13, Repo: "owner/other"}))
		return tx.RegisterProject(ctx, domain.Project{ID: "alias", RepositoryID: 12, Repo: "owner/repo"})
	}))
	first := readAutomations(t, handler)
	if len(first.Roles) != 8 || first.Roles[1].Holder != nil || first.Roles[2].Enabled || first.Roles[4].RepositoryID != nil ||
		*first.Roles[6].RepositoryID != 13 || first.Roles[6].Authority != "unavailable" {
		t.Fatal("aliased or unbound role acquired a binding")
	}
	seedAutomationHistory(t, st, p)
	seedAutomationHistory(t, st, seedAutomation(t, st, domain.LandApprovedPRs))
	automationOK(t, st.RefreshGuidance(ctx, p.Holder.Scope, guidancetest.Fetch("b", "new guidance"), store.GuidanceUpdate{}))
	after := readAutomations(t, handler)
	landing, cleanup := after.Roles[2], after.Roles[3]
	if first.AsOfRevision != after.AsOfRevision || after.AsOfRevision != serverRevision(t, st) ||
		len(landing.History) != 1 || len(cleanup.History) != 1 || landing.History[0].Verification[0].HandBack == nil {
		t.Fatal("missed internal progress or hand-back")
	}
	attempts := landing.History[0].Effects[0].Attempts
	if len(attempts) != 2 || attempts[0].Outcome != "absent" || attempts[1].Outcome != "uncertain" ||
		*attempts[0].Tip != strings.Repeat("b", 40) || *attempts[1].Tip != strings.Repeat("c", 40) {
		t.Fatal("retry relabeled the first target")
	}
	merge := cleanup.History[0]
	if merge.Event != domain.MergeObserved || *merge.MergeCommit != landing.History[0].Verification[0].Tip ||
		merge.Head != p.Guidance.Commit || *merge.Pin.Skill.Version != "1" ||
		merge.Pin.Skill.Digest != p.Guidance.Digest || cleanup.Guidance.Effective.Skill.Commit != guidancetest.Revision("b") ||
		cleanup.Guidance.Effective.Skill.Digest == p.Guidance.Digest || cleanup.Guidance.PendingStatus != "unavailable" ||
		cleanup.Guidance.Rollback != "unavailable" || cleanup.Guidance.SourceHold != "clear" ||
		cleanup.Guidance.Freshness != "current" {
		t.Fatal("misattributed guidance")
	}
	if cleanup.Authority != "unavailable" || len(cleanup.AvailableControls) != 0 ||
		cleanup.Grants[0].InFlight != 1 || cleanup.Grants[0].Uses != 2 || cleanup.Activity != "uncertain" ||
		cleanup.Progress.Through != 7 || len(cleanup.Attention) != 1 || merge.Advice[0].WaitUntil == nil {
		t.Fatal("lost uncertainty, hold, usage or wait")
	}
	states := map[int]string{}
	var offlinePending, childPending bool
	for _, e := range merge.Effects {
		if e.TrackerNumber != nil {
			states[*e.TrackerNumber] = e.State
		}
		if e.HostID != nil && *e.HostID == "offline" {
			offlinePending = e.State == "pending"
		}
		if e.ChildPR != nil {
			childPending = *e.ChildPR == 21 && e.Action == domain.RetargetPR && e.State == "pending"
		}
	}
	if states[18] != "confirmed" || states[19] != "uncertain" || !offlinePending || !childPending {
		t.Fatal(states)
	}
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RevokeAutomation(ctx, automationID(t, p.Guidance.Source), p.Build, operatorAt)
	}))
	revoked := readAutomations(t, handler).Roles[3]
	if !revoked.Guidance.SourceRevoked || !revoked.Guidance.Effective.Revoked || !revoked.Grants[0].Revoked {
		t.Fatal("source revocation lost")
	}
	if revoked.Guidance.SourceHold != "held" || readAutomations(t, handler).Roles[2].Guidance.SourceHold != "clear" {
		t.Fatal("revocation crossed roles")
	}
}

func TestGuidanceObservationStatus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc, st, _ := newOperatorService(t, signet.WithServedProjects([]domain.ProjectID{servedProject}))
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	p := seedAutomation(t, st, domain.MergeCleanup)
	for _, test := range []struct {
		problem       error
		pending, hold string
	}{{sg.ErrUnavailable, "pending", "clear"}, {sg.ErrInvalid, "incompatible", "held"}, {sg.ErrUnavailable, "incompatible", "held"}} {
		fetch := func(context.Context, sg.Policy, string, string) (sg.Candidate, error) {
			return sg.Candidate{}, test.problem
		}
		if err := st.RefreshGuidance(ctx, p.Holder.Scope, fetch, store.GuidanceUpdate{}); !errors.Is(err, test.problem) {
			t.Fatal(err)
		}
		status := readAutomations(t, handler)
		g := status.Roles[1].Guidance
		if g.Effective.Skill.Commit != p.Guidance.Commit || g.PendingStatus != test.pending || g.SourceHold != test.hold || g.Freshness != "current" || status.Roles[0].Guidance.SourceHold != "unavailable" {
			t.Fatal(g)
		}
	}
}

func TestAutomationRetryDelayExpiresWithoutRevisionChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := operatorAt
	svc, st, _ := newOperatorService(t, signet.WithServedProjects([]domain.ProjectID{servedProject}),
		signet.WithClock(func() time.Time { return now }))
	seedAutomationHistory(t, st, seedAutomation(t, st, domain.MergeCleanup))
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	uncertain := readAutomations(t, handler).Roles[1].History[0].Effects[1]
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		attempts, err := tx.AutomationAttempts(ctx, uncertain.Obligation)
		automationOK(t, err)
		_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{
			Attempt: uncertain.Attempts[0].AttemptID, Payload: attempts[0].Intent.Payload,
			Observed: operatorAt, Absence: &uncertain.Obligation,
		})
		return err
	}))
	waiting := readAutomations(t, handler)
	now = now.Add(time.Minute)
	after := readAutomations(t, handler)
	if waiting.Roles[1].History[0].Effects[1].State != "waiting" || after.Roles[1].History[0].Effects[1].State != "pending" ||
		waiting.AsOfRevision != after.AsOfRevision {
		t.Fatal("retry did not become pending at its deadline")
	}
}

func TestAutomationResumeRechecksGrantAfterRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	op := &automationOperator{}
	svc, st, _ := newOperatorService(t, signet.WithServedProjects([]domain.ProjectID{servedProject}), signet.WithAutomationOperator(op))
	p := seedAutomation(t, st, domain.MergeCleanup)
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	epoch := readAutomations(t, handler).SyncEpoch
	_, err := svc.Submit(ctx, automationCommand("pause", epoch, domain.PauseAutomation))
	automationOK(t, err)
	paused := readAutomations(t, handler)
	if !slices.Contains(paused.Roles[1].AvailableControls, domain.ResumeAutomation) {
		t.Fatal("missing resume before revocation")
	}
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RevokeAutomation(ctx, domain.Digest(p.Grants[0]), p.Build, operatorAt)
	}))
	cmd := automationCommand("resume", epoch, domain.ResumeAutomation)
	cmd.ControlAutomation.ControlRevision = 3
	if _, err := svc.Submit(ctx, cmd); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("resume after revocation", err)
	}
	after := readAutomations(t, handler)
	if !after.Roles[1].Paused || after.AsOfRevision != paused.AsOfRevision || op.recorded != 1 {
		t.Fatal("revoked grant restored")
	}
}

func TestAutomationControlsRecheckAuthorityAndReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	op := &automationOperator{}
	projects := signet.WithServedProjects([]domain.ProjectID{servedProject})
	svc, st, _ := newOperatorService(t, projects, signet.WithAutomationOperator(op))
	p := seedAutomation(t, st, domain.MergeCleanup)
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	before := readAutomations(t, handler)
	in := automationCommand("control", before.SyncEpoch, domain.PauseAutomation)
	for _, field := range []string{
		`"command_id":"control","expected_bindings":null`,
		`"command_id":"control","expected_entity_version":null`,
		`"Command_id":"control"`,
		`"command_id":"\ud800"`,
		`"command_id":"control","` + privateAutomationText + `":true`,
	} {
		body := fmt.Sprintf(`{%s,"device_id":"device-1","payload":{"kind":"control_automation","sync_epoch":%q,"project_id":%q,"repository_id":12,"role":"merge-cleanup","generation":2,"control_revision":1,"action":"pause"}}`, field, before.SyncEpoch, servedProject)
		r := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader([]byte(body)))
		if r.Code != 400 || strings.Contains(r.Body.String(), privateAutomationText) {
			t.Fatalf("malformed envelope: %d %s", r.Code, r.Body.String())
		}
	}
	post := func(command signet.ClientCommand, extra string, want int) string {
		t.Helper()
		payload, err := json.Marshal(command.ControlAutomation)
		automationOK(t, err)
		body := fmt.Sprintf(`{"command_id":%q,"device_id":%q,"payload":{"kind":"control_automation",%s%s}}`, command.CommandID, command.DeviceID, payload[1:len(payload)-1], extra)
		r := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader([]byte(body)))
		if r.Code != want || strings.Contains(r.Body.String(), privateAutomationText) {
			t.Fatalf("got %d %s, want %d", r.Code, r.Body.String(), want)
		}
		if want == 409 && !strings.Contains(r.Body.String(), `"current_automations"`) {
			t.Fatal("missing replacement")
		}
		return r.Body.String()
	}
	for _, change := range []func(*domain.AutomationControlRequest){
		func(p *domain.AutomationControlRequest) { p.SyncEpoch = "stale" },
		func(p *domain.AutomationControlRequest) { p.RepositoryID++ },
		func(p *domain.AutomationControlRequest) { p.Generation++ },
		func(p *domain.AutomationControlRequest) { p.ControlRevision++ },
		func(p *domain.AutomationControlRequest) { p.Role = domain.LandApprovedPRs },
	} {
		stale := in
		change(&stale.ControlAutomation)
		post(stale, "", 409)
	}
	bad := in
	bad.DeviceID = "device-2"
	post(bad, "", 403)
	bad = in
	bad.ControlAutomation.ProjectID = "not-served"
	post(bad, "", 400)
	bad = in
	bad.ControlAutomation.Action = "enable"
	post(bad, "", 400)
	for _, name := range []string{"Action", " action", "action ", "pre_action", "action_suffix"} {
		body := fmt.Sprintf(`{"device_id":"device-1","command_id":"control","payload":{
			%q:"pause","kind":"control_automation","sync_epoch":%q,"project_id":%q,
			"repository_id":12,"role":"merge-cleanup","generation":2,"control_revision":1}}`, name, before.SyncEpoch, servedProject)
		r := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader([]byte(body)))
		if r.Code != 400 {
			t.Fatalf("accepted noncanonical member %q: %d", name, r.Code)
		}
	}
	post(in, `,"source":"`+privateAutomationText+`"`, 400)
	post(in, `,"authority":{"enabled":true}`, 400)
	post(in, `,"generation":99`, 400)
	post(automationCommand("empty", before.SyncEpoch, domain.ReconcileAutomation), "", 400)
	unsupported := signet.NewService(st, projects)
	if _, err := unsupported.Submit(ctx, in); !errors.Is(err, domain.ErrAutomationUnsupported) {
		t.Fatal(err)
	}
	op.deny = true
	post(in, "", 400)
	op.deny = false
	op.fail = true
	post(in, "", 400)
	op.fail = false
	if !reflect.DeepEqual(before, readAutomations(t, handler)) || op.recorded != 0 {
		t.Fatal("refusal or failed adapter changed state")
	}
	seedAutomationHistory(t, st, p)
	first := post(in, "", 200)
	paused := readAutomations(t, handler)
	v := paused.Roles[1]
	if !v.Paused || v.ControlRevision != 3 || v.Grants[0].InFlight != 1 || !slices.Contains(v.AvailableControls, domain.ReconcileAutomation) {
		t.Fatal("pause lost in-flight work")
	}
	if first != post(in, "", 200) || op.recorded != 1 || serverRevision(t, st) != before.AsOfRevision+1 {
		t.Fatal("retry repeated action or changed receipt")
	}
	bad = in
	bad.ControlAutomation.Action = domain.ResumeAutomation
	post(bad, "", 400)
	automationOK(t, st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "other", DisplayName: "Other", Scope: domain.DeviceScopeOperator, PairedAt: operatorAt,
			Status: domain.DeviceActive,
		})
	}))
	bad = in
	bad.DeviceID = "other"
	if _, err := svc.Submit(ctx, bad); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatal("cross-device reuse", err)
	}
	run := func(action domain.AutomationControlAction, revision int64, want int) {
		t.Helper()
		cmd := automationCommand(fmt.Sprintf("%s-%d", action, revision), before.SyncEpoch, action)
		cmd.ControlAutomation.ControlRevision = revision
		post(cmd, "", want)
	}
	run(domain.ReconcileAutomation, 3, 200)
	if len(op.targets) != 1 || op.targets[0] != v.History[0].Effects[1].Attempts[0].AttemptID {
		t.Fatal("reconciliation escaped uncertain attempt")
	}
	run(domain.ResumeAutomation, 3, 200)
	run(domain.RevokeAutomation, 4, 200)
	run(domain.ResumeAutomation, 5, 400)
	if v := readAutomations(t, handler).Roles[1]; !v.Revoked || v.Enabled || len(v.AvailableControls) > 0 {
		t.Fatal("revoked authority restored")
	}
	if first != post(in, "", 200) {
		t.Fatal("replay returned newer revision")
	}
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		holder := p.Holder
		holder.Generation++
		holder.Scope.Project = privateAutomationText
		automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: holder.Scope.Project, RepositoryID: 12, Repo: "owner/repo"}))
		return tx.SetAutomationControl(ctx, domain.AutomationControl{
			Designation: holder, Consent: holder, Revision: 1, Transfer: &domain.AutomationTransfer{Cutoff: operatorAt, Exclusion: p.Build},
		})
	}))
	run(domain.ResumeAutomation, 5, 409)
	if readAutomations(t, handler).Roles[1].Authority != "superseded" {
		t.Fatal("alias transfer missed")
	}
	_, err := svc.Revoke(ctx, "other", "device-1")
	automationOK(t, err)
	post(in, "", 403)
}
