package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	wiringProject    = domain.ProjectID("project-1")
	wiringDevice     = domain.DeviceID("device-wiring")
	wiringIssue      = 7
	wiringEngineRun  = domain.RunID("run-wiring-engine")
	wiringReentryRun = domain.RunID("run-wiring-reentry")
)

type wiredDaemon struct {
	store     *store.Store
	late      *StartupBindings
	attention *signet.Service
	engine    *engine.Engine
	driver    *execfake.StageDriver
}

func composeWiredDaemon(
	t *testing.T, intake intakeFixture, readiness *projectReadinessSet, manual engine.ManualInitiator,
	projects ...domain.ProjectID,
) (*wiredDaemon, *ClaudeComposition) {
	t.Helper()
	d := &wiredDaemon{store: intake.store, late: &StartupBindings{}}
	var doctorAvailable atomic.Bool
	d.attention = newAttentionService(d.store, intake.blobs, StartOptions{Now: func() time.Time { return intake.now }},
		nil, "wiring-test", domain.ConnectionLoopback, nil,
		func(project domain.ProjectID) (engine.ManualInitiator, bool) {
			return manual, slices.Contains(projects, project)
		},
		nil, 0, &doctorAvailable, d.late, engine.NewRunningWork(), engine.NewVerificationProgress())
	wiring := &ClaudeComposition{
		readiness: readiness,
		janitor:   &janitorSession{janitor: &stubJanitorRunner{}},
		observePull: func(context.Context, string, int) (publish.PullObservation, error) {
			observed := exactPull("open", false)
			observed.HeadSHA = reentryTestNewHead
			return observed, nil
		},
		observeIssue: func(_ context.Context, _ string, number int) (publish.IssueObservation, error) {
			return publish.IssueObservation{Number: number, State: "open"}, nil
		},
		observeLabelIssues: func(context.Context, string, string) (publish.LabelIssuesObservation, error) {
			return publish.LabelIssuesObservation{Issues: labeledOpen(wiringIssue), RepositoryID: tipWatchRepositoryID}, nil
		},
	}
	wiring.issueClaims = stubIssueClaims{Open: true}
	wiring.projectAuthority = engine.FixedProjectAuthority(engine.ProjectAuthority{
		Repo: testTipWatch.Repo, RepositoryID: testTipWatch.RepositoryID,
	})
	wiring.served = ClaudeDriverConfig{
		Repo: testTipWatch.Repo, RepositoryID: testTipWatch.RepositoryID, BaseRef: testTipWatch.Branch,
	}
	wiring.observeRepositoryTip = func(context.Context, string, string) (string, error) { return tipA, nil }
	d.late.claude.Store(wiring)

	var err error
	d.driver = execfake.NewStageDriver()
	if d.engine, err = newClaudeEngine(d.store, d.attention, d.driver, wiring); err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: wiringDevice, DisplayName: "Mac", Status: domain.DeviceActive, PairedAt: intake.now,
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return d, wiring
}

type stubIssueClaims publish.IssueClaimEvidence

func (s stubIssueClaims) ReadIssueClaims(
	_ context.Context, repo string, repositoryID int64, number int,
) (publish.IssueClaimEvidence, error) {
	if repo != testTipWatch.Repo || repositoryID != testTipWatch.RepositoryID || number != wiringIssue {
		return publish.IssueClaimEvidence{}, fmt.Errorf("read claims of %s (%d) issue %d", repo, repositoryID, number)
	}
	return publish.IssueClaimEvidence(s), nil
}

func (stubIssueClaims) CanWrite(_ context.Context, repo string, author publish.EvidenceAuthor) (bool, error) {
	if repo != testTipWatch.Repo {
		return false, fmt.Errorf("read permission on %s", repo)
	}
	return author.Login == "private-member", nil
}

type unreadableIssueClaims struct{ stubIssueClaims }

func (unreadableIssueClaims) ReadIssueClaims(context.Context, string, int64, int) (publish.IssueClaimEvidence, error) {
	return publish.IssueClaimEvidence{}, errors.New("GitHub is down")
}

type wiringFixture struct {
	*wiredDaemon
	t         *testing.T
	readiness *readinessFixture
	evaluator *projectReadinessEvaluator
	loops     *ClaudeLoops
	initiator IntakeInitiator
	readyItem domain.AttentionItem
	claude    *ClaudeComposition
}

func newWiringFixture(t *testing.T) *wiringFixture {
	t.Helper()
	intake := newIntakeFixture(t)
	f := &wiringFixture{
		t:         t,
		readiness: readinessFixtureOn(t, intake.store),
		initiator: intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5),
		readyItem: reentryReadyItem(t, intake.store, wiringReentryRun),
	}
	f.initiator.ProjectID, f.initiator.Repo, f.initiator.RepositoryID = wiringProject, testTipWatch.Repo, tipWatchRepositoryID
	f.readiness.authority.ProjectID = wiringProject
	f.evaluator = f.readiness.evaluator(nil)
	if readiness := f.readiness.evaluate(f.evaluator); !readiness.Ready() {
		t.Fatalf("fresh project not ready: %+v", readiness.NotPassed())
	}

	manual := engine.ManualInitiator{PolicyKeys: f.initiator.PolicyKeys, CommitAuthor: f.initiator.CommitAuthor}
	var wiring *ClaudeComposition
	f.wiredDaemon, wiring = composeWiredDaemon(t, intake,
		readinessSetOf(f.evaluator), manual, wiringProject)

	f.claude = wiring

	noop := func(context.Context) error { return nil }
	var err error
	f.loops, err = ComposeClaudeLoops(t.Context(), f.store, f.attention, intake.blobs, ClaudeStartupConfig{
		Claude:           &ClaudeDriverConfig{OperatingMode: domain.ModeAttendedDev},
		DoctorInterval:   time.Hour,
		IntakeInitiators: []IntakeInitiator{f.initiator},
	}, wiring, intake.engine, noop, noop, f.late, &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *wiringFixture) queueEngineRun(t *testing.T) {
	t.Helper()
	f.approveRun(t, wiringProject, wiringEngineRun, "cmd-approve")
	f.requestStage(t, wiringEngineRun, "cmd-discuss")
}

func (d *wiredDaemon) approveRun(t *testing.T, project domain.ProjectID, run domain.RunID, approve string) {
	t.Helper()
	queued, err := d.engine.StartFakeRun(t.Context(), engine.FakeRunSpec{
		RunID: run, ProjectID: project,
		SpecDigest:   domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PolicyDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.decide(t, "approval-"+queued.ID, approve, domain.ActionApprove, "")
	if _, err := d.engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (d *wiredDaemon) requestStage(t *testing.T, run domain.RunID, discuss string) {
	t.Helper()
	d.driver.Script(domain.InvocationID("inv-"+discuss), execfake.StageScript{RunningInspects: 100, Outcome: execfake.OutcomeComplete})
	d.decide(t, "feedback-"+run, discuss, domain.ActionDiscuss, "proceed with stage work")
}

func (d *wiredDaemon) decide(t *testing.T, card domain.RunID, commandID string, action domain.Action, message string) {
	t.Helper()
	snap, err := d.attention.GetAttentionItem(t.Context(), domain.ItemID(card))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: wiringDevice, ExpectedEntityVersion: snap.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: snap.Item.ID, ItemVersion: snap.Item.ItemVersion, Action: action, Message: message,
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *wiringFixture) engineStarted(t *testing.T) bool {
	t.Helper()
	return f.started(t, "cmd-discuss")
}

func (d *wiredDaemon) started(t *testing.T, discuss string) bool {
	t.Helper()
	if _, err := d.engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, started := d.driver.StartSpec(domain.InvocationID("inv-" + discuss))
	return started
}

func (f *wiringFixture) submit(t *testing.T, commandID string) error {
	t.Helper()
	return f.submitTo(t, wiringProject, commandID)
}

func (d *wiredDaemon) submitTo(t *testing.T, project domain.ProjectID, commandID string) error {
	t.Helper()
	return d.submitSource(t, project, commandID, "New work")
}

func (d *wiredDaemon) submitSource(t *testing.T, project domain.ProjectID, commandID, source string) error {
	t.Helper()
	_, err := d.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: wiringDevice, Kind: domain.CommandKindSubmitTask,
		SubmitTask: signet.SubmitTaskPayload{ProjectID: project, Source: source},
	})
	return err
}

func (d *wiredDaemon) submitted(t *testing.T, commandID string) bool {
	t.Helper()
	err := d.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetTaskSubmission(t.Context(), commandID)
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func (f *wiringFixture) controlGate(t *testing.T) error {
	t.Helper()
	return f.gateFor(t, wiringProject)
}

func (d *wiredDaemon) gateFor(t *testing.T, project domain.ProjectID) error {
	t.Helper()
	return d.store.Read(t.Context(), func(tx *store.ReadTx) error {
		return d.late.ProjectReadinessGate(t.Context(), tx, project)
	})
}

func (f *wiringFixture) intake(t *testing.T) error {
	t.Helper()
	return f.loops.IntakeReconcilerLoop.reconcilePresent(t.Context(), f.initiator, wiringIssue)
}

func (f *wiringFixture) admitted(t *testing.T) bool {
	t.Helper()
	var admitted bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		occurrence, _, err := tx.LatestIntakeOccurrence(t.Context(), tipWatchRepositoryID, wiringIssue, f.initiator.Label)
		admitted = occurrence.Admission != nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admitted
}

func TestComposedDaemonAppliesTheReadinessGateWhereWorkStarts(t *testing.T) {
	t.Parallel()
	f := newWiringFixture(t)
	f.queueEngineRun(t)

	f.readiness.trust(readinessReviewDigest, selectorRepositoryID+1, "broken/**")
	f.readiness.refresh(f.evaluator)
	if f.engineStarted(t) {
		t.Error("the engine started a run while the project was not ready")
	}
	if err := f.submit(t, "cmd-broken"); !errors.Is(err, domain.ErrProjectNotReady) || f.submitted(t, "cmd-broken") {
		t.Errorf("client submission while not ready = %v, want ErrProjectNotReady and no record", err)
	}
	if err := f.controlGate(t); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Errorf("control routes' gate while not ready = %v, want ErrProjectNotReady", err)
	}
	if err := f.intake(t); !errors.Is(err, domain.ErrProjectNotReady) || f.admitted(t) {
		t.Errorf("label intake while not ready = %v, want ErrProjectNotReady and no admission", err)
	}
	if failures, err := reconcileActiveResource(f.loops.ActiveReconciler, t.Context()); err != nil ||
		len(failures) != 1 || !errors.Is(failures[0], domain.ErrProjectNotReady) {
		t.Errorf("reconciler re-entry while not ready = %v, %v; want one ErrProjectNotReady failure", failures, err)
	}
	if t.Failed() {
		return
	}
	assertNoReentry(t, f.store, wiringReentryRun)

	f.readiness.trust(readinessReviewDigest, selectorRepositoryID, "repaired/**")
	f.readiness.refresh(f.evaluator)
	if !f.engineStarted(t) {
		t.Error("the engine did not start the held run once the project was ready")
	}
	if err := f.submit(t, "cmd-repaired"); err != nil || !f.submitted(t, "cmd-repaired") {
		t.Errorf("client submission once ready = %v, want accepted and recorded", err)
	}
	if err := f.controlGate(t); err != nil {
		t.Errorf("control routes' gate once ready = %v", err)
	}
	if err := f.intake(t); err != nil || !f.admitted(t) {
		t.Errorf("label intake once ready = %v, want the occurrence admitted", err)
	}
	if failures, err := reconcileActiveResource(f.loops.ActiveReconciler, t.Context()); err != nil || len(failures) != 0 {
		t.Errorf("reconciler re-entry once ready = %v, %v", failures, err)
	}
	assertReentryStarted(t, f.store, f.readyItem,
		domain.ReadinessInvalidationHeadChanged, reentryTestBase, reentryTestNewHead)
}

func TestComposedDaemonLeavesAClaimedIssueAlone(t *testing.T) {
	t.Parallel()
	const daemonClaim = "<!-- work-claim:v1 -->\n\n**Claim:** freeside-task-9\n**Expires:** none"
	comment := func(author publish.EvidenceAuthor, body string) stubIssueClaims {
		return stubIssueClaims{Open: true, Comments: []publish.IssueClaimComment{{ID: 3, Author: author, Body: body}}}
	}
	bot := func(id int64) publish.EvidenceAuthor {
		return publish.EvidenceAuthor{ID: id, Bot: true, Association: "NONE"}
	}
	issue := fmt.Sprintf("https://github.com/%s/issues/%d", testTipWatch.Repo, wiringIssue)
	for name, tc := range map[string]struct {
		claims   issueClaimSource
		identity appBotIdentitySource
		want     error
	}{
		"hand-run claim": {
			claims: comment(publish.EvidenceAuthor{ID: 5, Association: "OWNER"}, "<!-- work-claim:v1 -->\n\n**Claim:** session"),
			want:   signet.ErrIssueClaimed,
		},
		"private member's claim": {
			claims: comment(publish.EvidenceAuthor{ID: 6, Login: "private-member", Association: "CONTRIBUTOR"},
				"<!-- work-claim:v1 -->\n\n**Claim:** session"),
			want: signet.ErrIssueClaimed,
		},
		"claims unreadable":         {claims: unreadableIssueClaims{}, want: signet.ErrIssueClaimUnchecked},
		"App's claim":               {claims: comment(bot(900), daemonClaim), identity: staticBotIdentity(900), want: signet.ErrIssueClaimed},
		"another bot's claim":       {claims: comment(bot(901), daemonClaim), identity: staticBotIdentity(900)},
		"App identity unresolvable": {claims: comment(bot(900), daemonClaim), identity: staticBotIdentity(0), want: signet.ErrIssueClaimUnchecked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newWiringFixture(t)
			f.claude.issueClaims, f.claude.appBotIdentity = tc.claims, tc.identity

			if err := f.submitSource(t, wiringProject, "cmd-issue", issue+"\n"); !errors.Is(err, tc.want) ||
				f.submitted(t, "cmd-issue") != (tc.want == nil) {
				t.Errorf("client submission = %v, want %v", err, tc.want)
			}
			if err := f.late.submissionCheck(f.store)(t.Context(), signet.PendingSubmission{ProjectID: wiringProject, Source: []byte(issue)}); !errors.Is(err, tc.want) {
				t.Errorf("control routes' check = %v, want %v", err, tc.want)
			}
			if err := f.intake(t); !errors.Is(err, tc.want) || f.admitted(t) != (tc.want == nil) {
				t.Errorf("label intake = %v, want %v", err, tc.want)
			}
			if err := f.submit(t, "cmd-prose"); err != nil {
				t.Errorf("prose submission = %v, want accepted without a check", err)
			}
			if err := f.submitSource(t, wiringProject, "cmd-other", "https://github.com/other/repo/issues/7"); err != nil {
				t.Errorf("another repository's issue = %v, want accepted without a check", err)
			}

			f.claude.issueClaims = stubIssueClaims{Open: true}
			if err := f.submitSource(t, wiringProject, "cmd-issue", issue+"\n"); err != nil || !f.submitted(t, "cmd-issue") {
				t.Errorf("client submission once released = %v, want accepted", err)
			}
			if err := f.intake(t); err != nil || !f.admitted(t) {
				t.Errorf("label intake once released = %v, want admitted", err)
			}
		})
	}
}

func TestClaimCheckLeavesEarlierSubmissionRefusalsAlone(t *testing.T) {
	t.Parallel()
	f := newWiringFixture(t)
	issue := fmt.Sprintf("https://github.com/%s/issues/%d", testTipWatch.Repo, wiringIssue)
	if err := f.submitSource(t, wiringProject, "cmd-first", issue); err != nil {
		t.Fatal(err)
	}
	f.claude.issueClaims = unreadableIssueClaims{}

	_, err := f.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: "cmd-again", DeviceID: wiringDevice, Kind: domain.CommandKindSubmitTask,
		SubmitTask: signet.SubmitTaskPayload{ProjectID: wiringProject, Source: issue, RefuseUnfinishedDuplicate: true},
	})
	if _, ok := errors.AsType[*signet.UnfinishedDuplicateError](err); !ok {
		t.Errorf("unfinished duplicate = %v, want UnfinishedDuplicateError", err)
	}
	if err := f.submitSource(t, "unconfigured", "cmd-unconfigured", issue); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unconfigured project = %v, want ErrNotFound", err)
	}
}

func TestSubmissionCheckPassesWithoutADriver(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	late := &StartupBindings{}
	if err := late.submissionCheck(f.store)(t.Context(), signet.PendingSubmission{
		ProjectID: wiringProject, Source: []byte("https://github.com/o/r/issues/7"),
	}); err != nil {
		t.Fatalf("check with no composition = %v, want none", err)
	}
}

type staticBotIdentity int64

func (id staticBotIdentity) Resolve(context.Context, string) (publish.AppBotIdentity, error) {
	return publish.AppBotIdentity{BotUserID: int64(id)}, nil
}

type twoProjectWiring struct {
	*wiredDaemon
	set    *projectReadinessSet
	served []*readinessFixture
}

func newTwoProjectWiring(t *testing.T) *twoProjectWiring {
	t.Helper()
	intake := newIntakeFixture(t)
	widgets := readinessFixtureOn(t, intake.store)
	w := &twoProjectWiring{served: []*readinessFixture{widgets, widgets.secondProject()}}
	var projects []ServedProject
	repositoryIDs := map[string]int64{}
	for _, f := range w.served {
		project := noImageServed(f.authority.ProjectID, f.authority.Repo, f.authority.RepositoryID, f.authority.BaseRef)
		project.SettingsRevisions = &domain.SettingsRevisions{Instance: 1, Project: storeReadinessSettings(t, f)}
		projects = append(projects, project)
		repositoryIDs[f.authority.Repo] = f.authority.RepositoryID
	}
	w.set = composeProjectReadiness(intake.store, ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving(projects),
		readinessReviewDigest, projectReadinessGitHub{
			observeTip: func(_ context.Context, repo, branch string) (string, error) {
				if branch != "main" {
					return "", fmt.Errorf("%s has no branch %q", repo, branch)
				}
				return selectorBase, nil
			},
			fetchTip: func(_ context.Context, repo, _, _, _ string) (int64, error) {
				return repositoryIDs[repo], nil
			},
			appBotIdentity: &fakeBotIdentity{},
		}, func() time.Time { return widgets.now })
	for _, e := range w.set.evaluators.list() {
		if readiness := widgets.evaluate(e); !readiness.Ready() {
			t.Fatalf("fresh %s not ready: %+v", e.project, readiness.NotPassed())
		}
	}

	initiator := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	w.wiredDaemon, _ = composeWiredDaemon(t, intake, w.set,
		engine.ManualInitiator{PolicyKeys: initiator.PolicyKeys, CommitAuthor: initiator.CommitAuthor},
		readinessProject, otherReadinessProject)
	return w
}

func storeReadinessSettings(t *testing.T, f *readinessFixture) int {
	t.Helper()
	sections := storedProject(f.authority.Repo, f.authority.RepositoryID, "main")
	sections[domain.ProjectSectionApprovedRecipe] = `"` + string(f.authority.ApprovedRecipe) + `"`
	sections[domain.ProjectSectionRecipeBinding] = strings.ReplaceAll(
		sections[domain.ProjectSectionRecipeBinding], storedTestDigest, string(f.authority.ApprovedRecipe))
	var record domain.ProjectSettingsRecord
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, section := range domain.AllProjectSettingsSections {
			value, ok := sections[section]
			if !ok {
				continue
			}
			if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
				ProjectID: f.authority.ProjectID, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, f.now); err != nil {
				return err
			}
		}
		var err error
		record, err = tx.ProjectSettingsRecord(t.Context(), f.authority.ProjectID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record.Revision
}

func (w *twoProjectWiring) refresh(t *testing.T) {
	t.Helper()
	if err := w.set.refresh(t.Context(), w.served[0].doctor()); err != nil {
		t.Fatal(err)
	}
}

func refusedForTrust(err error, project domain.ProjectID) bool {
	var notReady *domain.ProjectNotReadyError
	return errors.As(err, &notReady) && notReady.ProjectID == project &&
		len(notReady.NotPassed) > 0 && notReady.NotPassed[0].Check == domain.ProjectReadinessTrustProfile
}

func TestComposedDaemonHoldsOnlyTheProjectWhoseReadinessBroke(t *testing.T) {
	t.Parallel()
	w := newTwoProjectWiring(t)
	for at, fixture := range w.served {
		broken, healthy := fixture.authority.ProjectID, w.served[1-at].authority.ProjectID
		round := "break-" + string(broken)
		discuss := func(project domain.ProjectID) string { return "cmd-discuss-" + round + "-" + string(project) }
		submit := func(project domain.ProjectID, stage string) string {
			return "cmd-submit-" + round + "-" + stage + "-" + string(project)
		}
		run := func(project domain.ProjectID) domain.RunID {
			return domain.RunID("run-" + round + "-" + string(project))
		}
		for _, project := range []domain.ProjectID{broken, healthy} {
			w.approveRun(t, project, run(project), "cmd-approve-"+round+"-"+string(project))
		}
		for _, project := range []domain.ProjectID{broken, healthy} {
			w.requestStage(t, run(project), discuss(project))
		}

		fixture.trust(readinessReviewDigest, fixture.authority.RepositoryID+1, "broken/**")
		w.refresh(t)
		if w.started(t, discuss(broken)) {
			t.Errorf("%s: the engine started a run of the broken project %s", round, broken)
		}
		if !w.started(t, discuss(healthy)) {
			t.Errorf("%s: the engine held a run of the ready project %s", round, healthy)
		}
		if err := w.submitTo(t, broken, submit(broken, "broken")); !refusedForTrust(err, broken) ||
			w.submitted(t, submit(broken, "broken")) {
			t.Errorf("%s: client submission to the broken project = %v, want its trust_profile refusal and no record",
				round, err)
		}
		if err := w.submitTo(t, healthy, submit(healthy, "broken")); err != nil || !w.submitted(t, submit(healthy, "broken")) {
			t.Errorf("%s: client submission to the ready project %s = %v, want accepted and recorded", round, healthy, err)
		}
		if err := w.gateFor(t, broken); !refusedForTrust(err, broken) {
			t.Errorf("%s: control routes' gate for the broken project = %v, want its trust_profile refusal", round, err)
		}
		if err := w.gateFor(t, healthy); err != nil {
			t.Errorf("%s: control routes' gate for the ready project %s = %v", round, healthy, err)
		}

		fixture.trust(readinessReviewDigest, fixture.authority.RepositoryID, "repaired/**")
		w.refresh(t)
		if !w.started(t, discuss(broken)) {
			t.Errorf("%s: the engine did not start the held run once %s was repaired", round, broken)
		}
		if err := w.submitTo(t, broken, submit(broken, "repaired")); err != nil ||
			!w.submitted(t, submit(broken, "repaired")) {
			t.Errorf("%s: client submission once %s was repaired = %v, want accepted and recorded", round, broken, err)
		}
		if err := w.gateFor(t, broken); err != nil {
			t.Errorf("%s: control routes' gate once %s was repaired = %v", round, broken, err)
		}
		if t.Failed() {
			return
		}
	}
}
