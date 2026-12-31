package daemoncompose

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type authorityFixture struct {
	database       string
	a              *AutomationController
	now            time.Time
	trust          automationConsent
	profile        domain.AutomationTrustProfile
	admin, machine ed25519.PrivateKey
	roles          sync.Map
}

type delegationFixture struct {
	*authorityFixture
	t         *testing.T
	consent   automationConsent
	decision  automationDecision
	handover  engine.AutomationHandover
	shared    domain.Digest
	response  atomic.Pointer[automationDecision]
	effects   atomic.Pointer[map[domain.Digest]automationAuthorization]
	authorize atomic.Pointer[func(*automationDecision)]
	sent      int
	last      domain.AutomationIntent
}

func TestAutomationTransferBackAcrossInstallations(t *testing.T) {
	t.Parallel()
	a, b := newDelegation(t), newDelegation(t)
	a.run("setup")
	move := func(from, to *delegationFixture, revision int64) {
		t.Helper()
		h := from.handover
		h.PreviousTransfer, h.Previous, h.Old = from.decision.Transfer, h.Current, h.Next
		h.Current.Generation++
		h.LanderRead, h.CleanupRead = h.Current, h.Current
		h.Next.Generation = h.Current.Generation
		h.Next.Installation = to.a.session
		to.handover = h
		to.decision.Designation, to.consent.Enrollment.Holder = h.Next, h.Next
		to.decision.Grants[0].Holder = h.Next
		gid, err := to.decision.Grants[0].ID()
		requireDelegation(t, err)
		to.decision.Snapshot.Holder, to.decision.Snapshot.Revision = h.Next, revision
		to.decision.Snapshot.Grants = []domain.AutomationGrantID{gid}
		to.consent.Enrollment.Grants = to.decision.Snapshot.Grants
		to.publish()
	}
	move(a, b, 1)
	b.run("setup")
	move(b, a, 2)
	if _, err := a.a.Run(t.Context(), a.command("transfer")); err == nil {
		t.Fatal("accepted missing generation")
	}
	a.put("evidence/"+contentaddr.Hex(string(b.decision.Transfer)), b.handover)
	if v := a.run("transfer"); v.Generation != 3 || !v.Enabled || !v.Paused {
		t.Fatal("return transfer", v)
	}
}

func TestAutomationPreflightKeepsIndependentEvidence(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	probe := f.decision.Probe
	f.a.probe = func(context.Context, string, domain.AutomationHolder) (publish.AutomationProbe, error) {
		return probe, nil
	}
	d := f.decision
	d.Probe.Permissions = map[string]string{"metadata": "read", "actions": "read"}
	f.response.Store(&d)
	for _, c := range f.run("preflight").Checks {
		if c.Operation == string(domain.RetryCI) && len(c.Denied) == 0 {
			t.Fatal("local App rights masked a denied operation")
		}
	}
	d.Exclusive = false
	f.response.Store(&d)
	status := f.run("preflight")
	if status.Next != "" || status.InstallationID != probe.InstallationID {
		t.Fatal("local installation proved admission")
	}
	for _, observation := range status.Checks[0].Observed {
		if strings.Contains(observation, "repository") {
			t.Fatal("local App probe proved numeric repository")
		}
	}
}

func TestAutomationQueuedAuthorityLoss(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	key := f.queue()
	ctx := t.Context()
	for _, alter := range []func(*automationDecision){
		func(d *automationDecision) { d.Exclusive = false },
		func(d *automationDecision) {
			d.Probe.Permissions = map[string]string{"metadata": "read", "actions": "read"}
		},
		func(d *automationDecision) { x := *d.Effect; x.Base = "refs/heads/release"; d.Effect = &x },
		func(d *automationDecision) {
			x := *d.Effect
			x.Payload = delegationID(t, "different job")
			d.Effect = &x
		},
		func(d *automationDecision) { d.Snapshot.Evaluator = delegationID(t, "unadmitted") },
	} {
		d := f.decision
		alter(&d)
		f.response.Store(&d)
		if err := f.a.Dispatch(ctx, key); err == nil || f.sent != 0 {
			t.Fatal("queued effect escaped")
		}
	}
	f.publish()
	f.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		f.run("revoke")
		return f.mint(ctx, repo, h, action)
	}
	if err := f.a.Dispatch(ctx, key); err == nil || f.sent != 0 {
		t.Fatal("revoked during mint")
	}
	if v := f.run("inspect"); !v.Revoked || v.Uncertain != 0 || v.Unfinished != 1 {
		t.Fatal("unsent request left unresolved")
	}
	f.handover.Previous, f.handover.Old = f.handover.Current, f.handover.Next
	f.decision.Designation.Generation++
	f.handover.Next, f.consent.Enrollment.Holder = f.decision.Designation, f.decision.Designation
	f.handover.Current = engine.AutomationAssignment{Generation: 2, Landing: "standalone", Cleanup: "standalone"}
	f.handover.LanderRead, f.handover.CleanupRead = f.handover.Current, f.handover.Current
	f.publish()
	if _, err := f.a.Run(ctx, f.command("transfer")); err == nil {
		t.Fatal("stranded a reserved retry on the old grant")
	}
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		e, err := tx.AutomationEffect(ctx, key)
		if err != nil {
			return err
		}
		o, err := tx.AutomationOccurrence(ctx, e.Occurrence)
		if err != nil {
			return err
		}
		completed, err := transferEffectKey(o.Event, e)
		f.handover.Confirmed = []domain.Digest{completed}
		return err
	}))
	f.publish()
	if v := f.run("transfer"); v.Unfinished != 0 || v.Uncertain != 0 {
		t.Fatal("confirmed work still blocks transfer")
	}
}

func requireDelegation(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func delegationID(t *testing.T, v any) domain.Digest {
	t.Helper()
	id, err := domain.AutomationDigest(v)
	requireDelegation(t, err)
	return id
}

func (f *delegationFixture) put(name string, v any) {
	f.t.Helper()
	data, err := json.Marshal(v)
	requireDelegation(f.t, err)
	requireDelegation(f.t, os.WriteFile(filepath.Join(f.a.root, name), data, 0o600))
}

func (f *delegationFixture) publish() {
	f.t.Helper()
	f.decision.Transfer = delegationID(f.t, f.handover)
	f.decision.SharedTransfer = cmp.Or(f.shared, f.decision.Transfer)
	f.put("evidence/"+contentaddr.Hex(string(f.decision.Transfer)), f.handover)
	f.put("42-"+string(f.decision.Designation.Scope.Role)+".json", f.consent)
	d := f.decision
	f.response.Store(&d)
}

func (h *authorityFixture) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	raw, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	var q automationChallenge
	if strictjson.Decode(raw, &q, strictjson.RejectInvalidUTF8, 4096) != nil {
		return
	}
	role, ok := h.roles.Load(q.Scope.Role)
	if !ok {
		return
	}
	f := role.(*delegationFixture)
	d := *f.response.Load()
	d.Challenge = q
	if effects := f.effects.Load(); effects != nil {
		if effect, ok := (*effects)[q.Payload]; ok {
			d.Effect = &effect
		}
	}
	if authorize := f.authorize.Load(); authorize != nil {
		(*authorize)(&d)
	}
	b, err := json.Marshal(d)
	if err != nil {
		return
	}
	_ = json.NewEncoder(c).Encode(automationAttestation{Decision: d, Administrator: ed25519.Sign(h.admin, b), Machine: ed25519.Sign(h.machine, b)})
}

func newDelegation(t *testing.T) *delegationFixture {
	t.Helper()
	return newRoleDelegation(t, domain.LandApprovedPRs)
}

const idleCleanupPolicy = `{"version":1,"trackers":null,"retarget_children":false,"remove_branch":false,"keep_branches":[],"closure_wait_hours":24}`

func newRoleDelegation(t *testing.T, role domain.AutomationRole) *delegationFixture {
	t.Helper()
	return newPolicyDelegation(t, role, idleCleanupPolicy)
}

func newPolicyDelegation(t *testing.T, role domain.AutomationRole, policy string) *delegationFixture {
	t.Helper()
	f := newAuthority(t).delegate(t, role, policy)
	f.a.transports = []automationTransport{f}
	f.a.mint = f.mint
	return f
}

func newAuthority(t *testing.T) *authorityFixture {
	t.Helper()
	ctx := t.Context()
	database := filepath.Join(t.TempDir(), "freeside.db")
	st := storedDecisionStoreAt(t, database, map[domain.ProjectID]map[domain.ProjectSettingsSection]string{readinessProject: storedProject(selectorRepo, 42, "main"), "alias": storedProject(selectorRepo, 42, "main")})
	h := &authorityFixture{now: servedNow, database: database}
	h.a = installedAutomation(st, StartOptions{StateDir: t.TempDir(), Now: func() time.Time { return h.now }, ReadinessEnvironment: "prod", StoredExecution: &StoredExecution{Launch: RunLaunch{OperatingMode: domain.ModeUnattended}}})
	root, err := os.MkdirTemp("", "auth")
	requireDelegation(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	h.a.root = root
	requireDelegation(t, os.Mkdir(filepath.Join(root, "evidence"), 0o700))
	requireDelegation(t, os.Mkdir(filepath.Join(root, "receipts"), 0o700))
	requireDelegation(t, os.Mkdir(filepath.Join(root, "policies"), 0o700))
	for _, project := range []domain.ProjectID{readinessProject, "alias"} {
		requireDelegation(t, bindStartupProject(ctx, st, imageServed(project, selectorRepo, 42)))
	}
	readinessFixtureOn(t, st)
	requireDelegation(t, st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		h.profile, err = tx.LatestTrustProfile(ctx, selectorRepo)
		return err
	}))
	state, err := st.ServerState(ctx)
	requireDelegation(t, err)
	h.trust.SyncEpoch = state.SyncEpoch
	h.trust.Devices = []domain.DeviceID{"operator", "submit"}
	h.trust.Administrator, h.admin, err = ed25519.GenerateKey(rand.Reader)
	requireDelegation(t, err)
	h.trust.Machine, h.machine, err = ed25519.GenerateKey(rand.Reader)
	requireDelegation(t, err)
	h.a.runningBuild, err = ExecutableBuild()
	requireDelegation(t, err)
	listener, err := net.Listen("unix", filepath.Join(root, "authority.sock"))
	requireDelegation(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			h.serve(conn)
		}
	}()
	return h
}

func (a *authorityFixture) delegate(t *testing.T, role domain.AutomationRole, policy string) *delegationFixture {
	t.Helper()
	f := &delegationFixture{authorityFixture: a, t: t, consent: a.trust}
	h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: readinessProject, RepositoryID: 42, Role: role}, OwnerID: 7, Operator: "owner", Installation: "host", Generation: 1, AppID: 3, BotID: 4, AppInstallationID: 5}
	build := f.a.runningBuild
	id := delegationID(t, "policy")
	if role == domain.MergeCleanup {
		id = domain.Digest(contentaddr.Sum([]byte(policy)))
		requireDelegation(t, os.WriteFile(filepath.Join(f.a.root, "policies", contentaddr.Hex(string(id))), []byte(policy), 0o600))
	}
	b := domain.AutomationBounds{Mode: domain.ModeUnattended, Constructor: 1, Policy: id, Lineage: id, Capabilities: id, Profile: f.profile.ProfileDigest, Trust: delegationID(t, store.LandingExclusions(f.profile, engine.AutomationControlPaths))}
	guidance := guidancetest.Policy(t, domain.AutomationSnapshot{Holder: h}, nil)
	guidance.Holder, guidance.Release = domain.AutomationHolder{}, ""
	enrollment := engine.AutomationEnrollment{Holder: h, Guidance: &guidance, Evaluator: id, Ceiling: id, Build: build, Bounds: b}
	var err error
	b.Capabilities, err = enrollment.CapabilityDigest()
	requireDelegation(t, err)
	g := domain.AutomationGrant{Holder: h, Action: domain.RetryCI, Bounds: b, ValidFrom: f.now, ValidUntil: f.now.AddDate(100, 0, 0), Uses: 3, Cost: 8, Attempts: 3, Concurrency: 1, Backoff: time.Second}
	if role == domain.MergeCleanup {
		g.Action = domain.EditTracker
	}
	gid, err := g.ID()
	requireDelegation(t, err)
	pin := domain.AutomationSnapshot{Holder: h, Build: build, Lineage: id, Capabilities: b.Capabilities, Facts: id, Evaluator: id, Revision: 1, Grants: []domain.AutomationGrantID{gid}}
	enrollment.Bounds, enrollment.Grants = b, pin.Grants
	f.consent.Enrollment = enrollment
	f.decision = automationDecision{
		Designation: h, SharedAccounts: []int64{}, RepairSlots: []engine.AutomationRelease{}, Epoch: 1, Fence: 1, Exclusive: true, Admitted: true, InventoryComplete: true, Expires: f.now.Add(25 * time.Second), Grants: []domain.AutomationGrant{g}, Snapshot: pin,
		Probe: publish.AutomationProbe{RepositoryID: 42, OwnerID: 7, AppID: 3, BotID: 4, InstallationID: 5, Permissions: map[string]string{"metadata": "read", "actions": "write"}},
	}
	assignment := engine.AutomationAssignment{Generation: 1, Landing: "freeside", Cleanup: "standalone"}
	if role == domain.MergeCleanup {
		assignment.Landing, assignment.Cleanup = "standalone", "freeside"
	}
	f.handover = engine.AutomationHandover{
		Previous: engine.AutomationAssignment{Landing: "standalone", Cleanup: "standalone"}, Current: assignment, Next: h, LanderRead: assignment, CleanupRead: assignment,
		Blob: servedTipA, RemoteBlob: servedTipA, Cutoff: f.now.Add(-time.Hour), InventoryComplete: true, Excluded: true, CredentialsRetired: true, Drained: true, Reconciled: true, RetainedVerified: true, TransfersComplete: true,
		Installations: []engine.AutomationInstall{{Machine: "host", Lander: 1, Fixer: 1, Cleanup: 1, LockAbsent: true, Stopped: true, Pending: []int{}}},
		Confirmed:     []domain.Digest{}, PendingApprovals: []domain.Digest{}, HandBacks: []domain.Digest{}, UnfinishedCleanup: []domain.Digest{},
	}
	f.publish()
	a.roles.Store(role, f)
	return f
}

func (f *delegationFixture) Supports(a domain.AutomationAction) bool { return a == domain.RetryCI }
func (f *delegationFixture) Check(context.Context, domain.AutomationOccurrence, domain.AutomationEffect) error {
	return nil
}

func (f *delegationFixture) Start(_ context.Context, i domain.AutomationIntent, _ domain.AutomationOccurrence, _ domain.AutomationEffect, _ publish.InstallationToken) <-chan domain.AutomationReceipt {
	f.sent++
	f.last = i
	done := make(chan domain.AutomationReceipt)
	close(done)
	return done
}

func (f *delegationFixture) mint(_ context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
	rights, err := publish.AutomationPermissions(action)
	return publish.InstallationToken{Token: "fixture", Repo: repo, RegistrationID: h.AppID, RepositoryID: h.Scope.RepositoryID, InstallationID: h.AppInstallationID, ExpiresAt: f.now.Add(time.Minute), Permissions: rights}, err
}

func (f *delegationFixture) command(op string) AutomationCommand {
	f.t.Helper()
	q := AutomationCommand{Operation: "inspect", Scope: f.decision.Designation.Scope}
	v, err := f.a.Run(f.t.Context(), q)
	requireDelegation(f.t, err)
	q.Operation, q.Holder, q.Generation, q.Revision, q.Next = op, v.Holder, v.Generation, v.Revision, delegationID(f.t, f.decision.Designation)
	return q
}

func (f *delegationFixture) run(op string) AutomationStatus {
	f.t.Helper()
	v, err := f.a.Run(f.t.Context(), f.command(op))
	requireDelegation(f.t, err)
	return v
}

func (f *delegationFixture) refresh(letter, text string) {
	f.t.Helper()
	requireDelegation(f.t, f.a.st.RefreshGuidance(f.t.Context(), f.decision.Designation.Scope, guidancetest.Fetch(letter, text), store.GuidanceUpdate{}))
}

func (f *delegationFixture) rollback(key ed25519.PrivateKey, to domain.Digest) skillguidance.Authorization {
	f.t.Helper()
	var a skillguidance.Authorization
	requireDelegation(f.t, f.a.st.Read(f.t.Context(), func(tx *store.ReadTx) error {
		status, err := tx.GuidanceStatus(f.t.Context(), f.decision.Designation.Scope)
		if err != nil {
			return err
		}
		a.Decision = skillguidance.Decision{
			Action: "rollback", Epoch: status.Epoch, Control: status.Control, Observation: status.Observation,
			From: status.Snapshot, To: to, Approver: "release reviewer", Reason: "restore", Evidence: to,
		}
		message, err := json.Marshal(a.Decision)
		a.Signature = ed25519.Sign(key, message)
		return err
	}))
	return a
}

func (f *delegationFixture) observe(pr int) domain.AutomationOccurrence {
	f.t.Helper()
	s := f.decision.Designation.Scope
	event := domain.AutomationEvent{Scope: s, ID: fmt.Sprintf("approval-%d", pr), PR: pr, Kind: domain.ApprovalObserved, Position: f.now.Unix(), At: f.now, Approval: &domain.AutomationLabelEvent{ActorID: 12, Head: servedTipA}}
	f.record(event)
	return domain.AutomationOccurrence{Event: event, Landing: &domain.LandingArtifact{BaseRef: "refs/heads/main", HeadRef: "refs/heads/change", Permission: "write", DeclaredScope: []string{"src/**"}, Proof: delegationID(f.t, event)}}
}

func (f *delegationFixture) record(event domain.AutomationEvent) {
	f.t.Helper()
	ctx, s := f.t.Context(), event.Scope
	requireDelegation(f.t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		progress, err := tx.AutomationProgress(ctx, s)
		if err != nil {
			return err
		}
		if progress.Revision > 0 {
			return tx.ObserveAutomation(ctx, event, nil)
		}
		return tx.ObserveAutomation(ctx, event, &domain.AutomationProgress{Scope: s, Revision: 1, Cutoff: f.handover.Cutoff.Unix(), Through: event.Position})
	}))
}

func (f *delegationFixture) queue() domain.Digest {
	f.t.Helper()
	f.run("setup")
	f.refresh("a", "v1")
	f.run("resume")
	ctx := f.t.Context()
	o := f.observe(11)
	event := o.Event
	id, err := f.a.Begin(ctx, o)
	requireDelegation(f.t, err)
	e := domain.AutomationEffect{Occurrence: id, Action: domain.RetryCI, Head: servedTipA, Job: &domain.AutomationCIJob{RunID: 9, JobID: 10}}
	requireDelegation(f.t, f.a.st.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.RecordAutomationEffect(ctx, e) }))
	changes := []domain.LandingTreeChange{{Path: "src/main.go", After: domain.LandingTreeEntry{Mode: "100644", Object: servedTipA}}}
	f.decision.Effect = &automationAuthorization{Payload: delegationID(f.t, e), Grant: f.decision.Snapshot.Grants[0], Cost: 2, PR: event.PR, Head: e.Head, Base: o.Landing.BaseRef, Changes: engine.AutomationChanges{Complete: true, Proposed: changes, Integrated: changes}}
	f.publish()
	key, err := e.Key()
	requireDelegation(f.t, err)
	return key
}

func TestAutomationExclusiveAdmissionAndRollback(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	if v := f.run("preflight"); v.Admission != "verified" || v.Enabled || len(v.Checks) == 0 {
		t.Fatal("bad preflight", v.Admission)
	}
	q := f.command("setup")
	for _, mutate := range []func(*automationDecision){
		func(d *automationDecision) { d.Exclusive = false },
		func(d *automationDecision) { d.Designation.Scope.Project = "alias" },
		func(d *automationDecision) { d.Designation.Generation++ },
		func(d *automationDecision) { d.Snapshot.Build = delegationID(t, "obsolete") },
		func(d *automationDecision) { d.Probe.BotID++ },
		func(d *automationDecision) { d.InventoryComplete = false },
	} {
		d := f.decision
		mutate(&d)
		f.response.Store(&d)
		if _, err := f.a.Run(t.Context(), q); err == nil {
			t.Fatal("accepted unsupported admission")
		}
	}
	f.publish()
	v := f.run("setup")
	if !v.Paused || v.Generation != 1 || v.Revision != 2 {
		t.Fatal("wrong control", v)
	}
	if _, err := f.a.Run(t.Context(), q); !errors.Is(err, store.ErrStaleWrite) {
		t.Fatal("stale setup", err)
	}
	f.run("resume")
	f.run("pause")
	f.run("drain")
	f.run("revoke")
	f.decision.Snapshot.Revision++
	f.publish()
	if v := f.run("preflight"); v.Admission == "verified" || v.Next != "" || len(v.Holds) == 0 {
		t.Fatal("verified revoked holder")
	}
	if _, err := f.a.Run(t.Context(), f.command("resume")); err == nil {
		t.Fatal("resume renewed grant")
	}
	f.handover.Previous = f.handover.Current
	f.handover.Old = f.decision.Designation
	f.decision.Designation.Generation++
	f.consent.Enrollment.Holder = f.decision.Designation
	f.handover.Next = f.decision.Designation
	f.handover.Current = engine.AutomationAssignment{Generation: 2, Landing: "standalone", Cleanup: "standalone"}
	f.handover.LanderRead = f.handover.Current
	valid := f.handover
	f.handover.Old = domain.AutomationHolder{}
	f.handover.Previous.Landing = "standalone"
	f.handover.Current.Landing = "freeside"
	f.handover.LanderRead, f.handover.CleanupRead = f.handover.Current, f.handover.Current
	f.publish()
	if _, err := f.a.Run(t.Context(), f.command("transfer")); err == nil {
		t.Fatal("revocation treated as return to standalone")
	}
	f.handover = valid
	f.publish()
	if _, err := f.a.Run(t.Context(), f.command("transfer")); err == nil {
		t.Fatal("partial status reads")
	}
	f.handover.CleanupRead = f.handover.Current
	f.publish()
	f.a.probe = func(context.Context, string, domain.AutomationHolder) (publish.AutomationProbe, error) {
		return publish.AutomationProbe{}, domain.ErrAutomationUnsupported
	}
	preflight := f.run("preflight")
	if preflight.Admission != "verified" || preflight.Next == "" || len(preflight.Holds) == 0 {
		t.Fatal("retired App blocked rollback or lost diagnostic")
	}
	q = f.command("transfer")
	q.Next = preflight.Next
	v, err := f.a.Run(t.Context(), q)
	requireDelegation(t, err)
	if v.Enabled || !v.Revoked || v.Generation != 2 {
		t.Fatal("rollback did not fence delegate")
	}
}

func TestAutomationDispatchInterruptionAndRecovery(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	key := f.queue()
	ctx := t.Context()
	f.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		f.run("pause")
		return f.mint(ctx, repo, h, action)
	}
	if err := f.a.Dispatch(ctx, key); err == nil || f.sent != 0 {
		t.Fatal("pause lost", err)
	}
	f.a.mint = f.mint
	f.run("resume")
	if err := f.a.Dispatch(ctx, key); err == nil || f.sent != 0 {
		t.Fatal("backoff lost")
	}
	f.now = f.now.Add(time.Second)
	old := f.decision.Snapshot
	f.decision.Snapshot.Revision += 2
	f.publish()
	if _, err := f.a.Run(ctx, f.command("setup")); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("repeated setup stranded queued work", err)
	}
	f.decision.Snapshot = old
	f.publish()
	f.refresh("b", "v2")
	if err := f.a.Dispatch(ctx, key); err == nil || f.sent != 1 || f.last.Number != 2 {
		t.Fatal("lost response", err, f.sent)
	}
	if err := f.a.Dispatch(ctx, key); err == nil || f.sent != 1 {
		t.Fatal("duplicated attempt")
	}
	if v := f.run("revoke"); v.Uncertain != 1 {
		t.Fatal("revocation lost uncertainty")
	}
	r := domain.AutomationReceipt{Attempt: delegationID(t, f.last), Payload: f.last.Payload, Observed: f.now, Landing: &domain.LandingReceipt{ResultHead: servedTipA, Evidence: delegationID(t, "observed")}}
	b, err := json.Marshal(r)
	requireDelegation(t, err)
	f.put("receipts/"+contentaddr.Hex(string(r.Attempt)), observedAutomation{Receipt: r, Signature: ed25519.Sign(f.admin, b)})
	restart := installedAutomation(f.a.st, StartOptions{Now: f.a.now})
	restart.root = f.a.root
	requireDelegation(t, restart.recoverAtStart(ctx))
	if v := f.run("inspect"); v.Uncertain != 0 || !v.Revoked {
		t.Fatal("lost outcome after revocation")
	}
	requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
		usage, err := tx.AutomationUsage(ctx, f.last.Grant)
		if usage.Uses != 2 || usage.Cost != 4 || usage.InFlight != 0 {
			t.Fatal(usage)
		}
		return err
	}))
}

func TestAutomationSetupEnrollsConsentedGuidance(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	ctx := t.Context()
	begin := func(pr int, want bool) {
		t.Helper()
		if _, err := f.a.Begin(ctx, f.observe(pr)); (err == nil) != want || (!want && !errors.Is(err, domain.ErrAutomationDenied)) {
			t.Fatal("begin", pr, err)
		}
	}
	f.run("setup")
	f.run("resume")
	begin(1, false)
	f.refresh("a", "v1")
	begin(2, true)
	consent := f.consent
	policy := *consent.Enrollment.Guidance
	policy.FreshSeconds *= 2
	f.consent.Enrollment.Guidance = &policy
	f.publish()
	begin(3, false)
	f.decision.Snapshot.Revision = f.run("inspect").SnapshotRevision + 1
	f.publish()
	if v := f.run("setup"); v.Paused {
		t.Fatal("repeated setup paused a running role")
	}
	begin(4, false)
	f.refresh("a", "v1")
	begin(5, true)
	f.consent = consent
	f.publish()
	begin(6, false)
}

func TestAutomationSetupKeepsRolledBackGuidanceOut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ rollback, transfer bool }{
		"repeated setup":                   {rollback: true},
		"transfer to another project":      {rollback: true, transfer: true},
		"upstream revert without rollback": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDelegation(t)
			ctx := t.Context()
			_, recovery, err := ed25519.GenerateKey(rand.Reader)
			requireDelegation(t, err)
			f.consent.Enrollment.Guidance.RecoveryKey = recovery.Public().(ed25519.PublicKey)
			f.publish()
			publish := func(letter, text string, u store.GuidanceUpdate, want error) {
				t.Helper()
				channel := []string{"f", "a", "b", "c", "9", "8"}
				fetch := func(_ context.Context, p skillguidance.Policy, boundary, _ string) (skillguidance.Candidate, error) {
					out := guidancetest.Export(p.Holder.Scope.Role, letter, text)
					merge := out.History[0]
					out.History = nil
					for i := slices.Index(channel, letter); i > 0; i-- {
						merge.Commit, merge.Parent = guidancetest.Revision(channel[i]), guidancetest.Revision(channel[i-1])
						out.History = append(out.History, merge)
						if merge.Commit == boundary {
							break
						}
					}
					return out, nil
				}
				if err := f.a.st.RefreshGuidance(ctx, f.decision.Designation.Scope, fetch, u); !errors.Is(err, want) {
					t.Fatal("publish", letter, text, err)
				}
			}
			f.run("setup")
			publish("a", "v1", store.GuidanceUpdate{}, nil)
			good := f.run("inspect").Snapshot
			publish("b", "v2", store.GuidanceUpdate{}, nil)
			if c.rollback {
				rollback := f.rollback(recovery, good)
				publish("a", "v1", store.GuidanceUpdate{Decision: &rollback}, nil)
			}
			op := "setup"
			if c.transfer {
				op = "transfer"
				h := &f.handover
				h.Previous, h.Old, h.PreviousTransfer = h.Current, h.Next, f.decision.Transfer
				h.Current.Generation++
				h.LanderRead, h.CleanupRead = h.Current, h.Current
				h.Next.Generation, h.Next.Scope.Project = h.Current.Generation, "alias"
				f.decision.Designation, f.consent.Enrollment.Holder = h.Next, h.Next
				f.decision.Grants[0].Holder, f.decision.Snapshot.Holder = h.Next, h.Next
				gid, err := f.decision.Grants[0].ID()
				requireDelegation(t, err)
				f.decision.Snapshot.Grants = []domain.AutomationGrantID{gid}
				f.consent.Enrollment.Grants = f.decision.Snapshot.Grants
			}
			f.decision.Snapshot.Revision = f.run("inspect").SnapshotRevision + 1
			f.publish()
			f.run(op)
			if !c.rollback {
				publish("c", "v1", store.GuidanceUpdate{}, nil)
				return
			}
			f.run("resume")
			publish("b", "v2", store.GuidanceUpdate{}, skillguidance.ErrInvalid)
			publish("c", "v2", store.GuidanceUpdate{}, skillguidance.ErrInvalid)
			if _, err := f.a.Begin(ctx, f.observe(1)); !errors.Is(err, domain.ErrAutomationDenied) {
				t.Fatal("began on rolled-back guidance", err)
			}
			publish("9", "v1", store.GuidanceUpdate{}, nil)
			if _, err := f.a.Begin(ctx, f.observe(2)); err != nil {
				t.Fatal("restored text stayed held", err)
			}
			publish("8", "v3", store.GuidanceUpdate{}, nil)
			f.decision.Snapshot.Revision = f.run("inspect").SnapshotRevision + 1
			f.publish()
			f.run("setup")
			publish("8", "v3", store.GuidanceUpdate{}, nil)
		})
	}
}

func TestAutomationPairedControls(t *testing.T) {
	t.Parallel()
	f := newDelegation(t)
	f.run("setup")
	f.refresh("a", "v1")
	v := f.run("inspect")
	ctx := t.Context()
	s := v.Designation.Scope
	svc := signet.NewService(f.a.st, signet.WithClock(f.a.now), signet.WithServedProjects([]domain.ProjectID{s.Project}), signet.WithAutomationOperator(f.a))
	requireDelegation(t, f.a.st.Write(ctx, func(tx *store.WriteTx) error {
		for id, scope := range map[domain.DeviceID]domain.DeviceScope{"operator": domain.DeviceScopeOperator, "submit": domain.DeviceScopeSubmitOnly} {
			if err := tx.PutDevice(ctx, domain.Device{ID: id, DisplayName: "test", Status: domain.DeviceActive, PairedAt: f.now, Scope: scope}); err != nil {
				return err
			}
		}
		return nil
	}))
	offer := func(want bool) {
		view, err := f.a.PrepareAutomationStatus(ctx, "operator", []domain.ProjectID{s.Project})
		requireDelegation(t, err)
		requireDelegation(t, f.a.st.Read(ctx, func(tx *store.ReadTx) error {
			got, err := f.a.Authorized(view, tx, "operator", v.Designation, v.Revision, v.Snapshot, domain.ResumeAutomation, f.now)
			if got != want {
				t.Fatal("resume offer", got, err)
			}
			return err
		}))
	}
	d := f.decision
	d.Exclusive = false
	f.response.Store(&d)
	offer(false)
	f.publish()
	offer(true)
	setPause := func(value json.RawMessage) {
		t.Helper()
		requireDelegation(t, f.a.st.Write(ctx, func(tx *store.WriteTx) error {
			_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
				Section: domain.InstanceSectionExecutionPause, Value: value, SetBy: "cli:operator",
			}, f.now)
			return err
		}))
	}
	setPause(json.RawMessage(`{"state":"requested"}`))
	offer(false)
	setPause(nil)
	in := signet.ClientCommand{CommandID: "resume", DeviceID: "submit", Kind: domain.CommandKindControlAutomation, ControlAutomation: domain.AutomationControlRequest{SyncEpoch: f.consent.SyncEpoch, ProjectID: s.Project, RepositoryID: 42, Role: s.Role, Generation: 1, ControlRevision: v.Revision, Action: domain.ResumeAutomation}}
	if _, err := svc.Submit(ctx, in); !errors.Is(err, signet.ErrDeviceScopeRefused) {
		t.Fatal(err)
	}
	in.DeviceID = "operator"
	_, err := svc.Submit(ctx, in)
	requireDelegation(t, err)
	_, err = svc.Submit(ctx, in)
	requireDelegation(t, err)
	if f.run("inspect").Revision != 3 {
		t.Fatal("replay changed control")
	}
	in.CommandID = "stale"
	if _, err = svc.Submit(ctx, in); err == nil || !strings.Contains(err.Error(), "binding changed") {
		t.Fatal("stale resume", err)
	}
	if _, err = f.a.st.NewEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	f.run("pause")
	if _, err = f.a.Run(ctx, f.command("resume")); err == nil {
		t.Fatal("restored database resumed")
	}
}
