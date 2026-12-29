package daemoncompose

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	mt "github.com/freeside-ai/freeside/daemon/internal/checkoutmaintenance/maintenancetest"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type cleanupRegistry struct {
	onDiscover func()
	root       string
	inventory  domain.MaintenanceDiscovery
	call       domain.MaintenanceApply
}

func (r *cleanupRegistry) Discover(context.Context, domain.MaintenanceScope) (domain.MaintenanceDiscovery, error) {
	if r.onDiscover != nil {
		r.onDiscover()
	}
	return r.inventory, nil
}

func (r *cleanupRegistry) AdmitOnce(_ context.Context, a domain.MaintenanceApply) error {
	r.call = a
	return atomicfile.WriteFileNoReplace(filepath.Join(r.root, contentaddr.Hex(string(a.Attempt))), []byte(a.Intent.Payload), 0o600)
}

func (r *cleanupRegistry) localGate(tree *mt.Fixture) *cordonhost.MaintenanceGate {
	return &cordonhost.MaintenanceGate{Host: domain.DaemonHostID, Registry: r, Operations: tree.Executor(), LookupAccount: func() (cordonhost.Account, error) { return cordonhost.Account{Name: "run", UID: 501}, nil }}
}

func (f *delegationFixture) registerCheckout(host domain.ExecutionHostID, checkout string, action domain.AutomationAction, known bool) hostBinding {
	t := f.t
	t.Helper()
	g := f.decision.Grants[0]
	g.Action = action
	g.Host = &domain.AutomationHost{ID: host, Checkout: checkout}
	b := hostBinding{Scope: domain.MaintenanceScope{Scope: g.Holder.Scope, Host: host, Action: action, Name: "run", UID: 501}}
	if host == domain.DaemonHostID {
		g.Host.Account.DaemonOwner = true
	} else {
		g.Host.Account.Name = new(b.Scope.Name)
		b.Reach = &domain.HostReach{Address: "fixture.lan", HostKey: testHostKey}
		mt.Must(t, f.a.st.Write(t.Context(), func(tx *store.WriteTx) error {
			return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{ID: host, Name: "fixture", Reach: b.Reach, RunAccount: g.Host.Account})
		}))
	}
	if known {
		b.Registration = &domain.MaintenanceRegistration{Scope: b.Scope, Checkout: checkout, Root: "root", Clone: checkout, Worktree: "tree", Revision: 1}
	} else {
		b.ExpectAbsent = true
	}
	var err error
	b.Grant, err = g.ID()
	mt.Must(t, err)
	f.decision.Grants = append(f.decision.Grants, g)
	f.decision.Snapshot.Grants = append(f.decision.Snapshot.Grants, b.Grant)
	f.consent.Enrollment.Grants = f.decision.Snapshot.Grants
	mt.Must(t, os.MkdirAll(filepath.Join(f.a.root, "registrations"), 0o700))
	f.put("registrations/"+string(b.Grant), b)
	return b
}

func (f *delegationFixture) cleanup(o domain.AutomationOccurrence) *hostMaintenance {
	m := &hostMaintenance{verify: func(context.Context, domain.AutomationScope, int) (domain.PullMergeFact, domain.CleanupArtifact, error) {
		return *o.Event.Merge, *o.Cleanup, nil
	}}
	f.a.maintenance = m
	f.a.transports = nil
	f.a.mint = nil
	return m
}

func (f *delegationFixture) restartCleanup() {
	old := f.a
	f.a = installedAutomation(old.st, StartOptions{Now: old.now})
	f.a.root, f.a.mode, f.a.runningBuild = old.root, old.mode, old.runningBuild
	mt.Must(f.t, f.a.recoverAtStart(f.t.Context()))
}

func (f *delegationFixture) pass() AutomationStatus {
	f.t.Helper()
	f.a.wakeMaintenance(f.t.Context(), slog.Default())
	f.a.maintenance.scans.Wait()
	f.a.maintenance.tasks.Wait()
	return f.run("inspect")
}

func (f *delegationFixture) authorizeMaintenance(o domain.AutomationOccurrence, tree *mt.Fixture, g domain.AutomationGrant) {
	t := f.t
	c := &domain.MaintenanceComparison{Registration: tree.Registration, HeadRef: o.Cleanup.HeadRef, BaseRef: o.Event.Merge.BaseRef, MergeCommit: tree.Target}
	e := domain.AutomationEffect{Occurrence: delegationID(t, o), Action: g.Action, Head: tree.Head, Host: g.Host, Maintenance: c}
	if g.Action == domain.FastForwardLocalBase {
		e.Branch = &c.BaseRef
		c.Base = &domain.MaintenanceBase{Old: tree.Old, Target: tree.Target, Bundle: mt.Bundle(tree.Old, tree.Bundle)}
	}
	if g.Action == domain.PruneLocalRef {
		e.Branch = &c.HeadRef
	}
	gid, err := g.ID()
	mt.Must(t, err)
	f.decision.Effect = &automationAuthorization{Payload: delegationID(t, e), Grant: gid, Host: g.Host, Cost: 1, PR: o.Event.PR, Head: e.Head, Base: c.BaseRef}
	f.publish()
}

func TestCleanupRechecksAuthorityAfterReservation(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"pause", "revoke"} {
		t.Run(op, func(t *testing.T) {
			f := newRoleDelegation(t, domain.MergeCleanup)
			b := f.registerCheckout(domain.DaemonHostID, "local", domain.RemoveCheckout, true)
			tree := mt.New(t, *b.Registration, true)
			tree.Proof.UID, tree.Proof.Account = b.Scope.UID, b.Scope.Name
			o := f.adoptManual(tree.Head, tree.Target)
			m := f.cleanup(o)
			registry := &cleanupRegistry{root: t.TempDir(), inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{tree.Registration}}}
			m.local = registry.localGate(tree)
			f.authorizeMaintenance(o, tree, f.decision.Grants[1])
			verify := m.verify
			reserved, resume := make(chan struct{}), make(chan struct{})
			n := 0
			m.verify = func(ctx context.Context, s domain.AutomationScope, pr int) (domain.PullMergeFact, domain.CleanupArtifact, error) {
				n++
				if n == 2 {
					close(reserved)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				}
				return verify(ctx, s, pr)
			}
			f.a.wakeMaintenance(t.Context(), slog.Default())
			m.scans.Wait()
			done := make(chan struct{})
			go func() { m.tasks.Wait(); close(done) }()
			select {
			case <-reserved:
			case <-done:
				t.Fatal("no reservation")
			}
			v := f.run(op)
			close(resume)
			<-done
			if v.Uncertain != 1 || registry.call.Attempt != "" || f.run("inspect").Uncertain != 0 {
				t.Fatal("sent after authority changed", v.HostCleanup)
			}
			if _, err := os.Stat(tree.Root + "/tree/file"); err != nil {
				t.Fatal(err)
			}
			if op == "revoke" {
				return
			}
			f.run("resume")
			if v = f.pass(); v.Unfinished != 1 || registry.call.Attempt != "" {
				t.Fatal("skipped backoff")
			}
			f.now = f.now.Add(time.Second)
			if v = f.pass(); v.Unfinished != 0 || registry.call.Intent.Number != 2 || v.HostCleanup[0].State != "confirmed" {
				t.Fatal(v.HostCleanup)
			}
			if _, err := os.Stat(tree.Root + "/tree"); !os.IsNotExist(err) || tree.Git(t, "repo", "rev-parse", "change") != tree.Head {
				t.Fatal("checkout and ref were not separated")
			}
			if err := (&cleanupRegistry{root: registry.root}).AdmitOnce(t.Context(), registry.call); !errors.Is(err, os.ErrExist) {
				t.Fatal("replayed consumed attempt", err)
			}
		})
	}
}

func TestCleanupRejectsAmbiguousGrants(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	f.registerCheckout(domain.DaemonHostID, "local", domain.PruneLocalRef, true)
	g := f.decision.Grants[1]
	g.Uses++
	gid, err := g.ID()
	mt.Must(t, err)
	f.decision.Grants = append(f.decision.Grants, g)
	f.decision.Snapshot.Grants = append(f.decision.Snapshot.Grants, gid)
	f.consent.Enrollment.Grants = f.decision.Snapshot.Grants
	f.publish()
	if _, err = f.a.Run(t.Context(), f.command("setup")); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("admitted ambiguous grants", err)
	}
}

func TestCleanupRequiresLiveDiscoveryAndOriginalPin(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	b := f.registerCheckout(domain.DaemonHostID, "local", domain.RemoveCheckout, false)
	o := f.adoptManual(servedTipA, servedTipB)
	m := f.cleanup(o)
	tree := mt.New(t, domain.MaintenanceRegistration{Scope: b.Scope}, true)
	r := &cleanupRegistry{inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{}}, onDiscover: func() {
		d := f.decision
		d.Exclusive = false
		f.response.Store(&d)
	}}
	m.local = r.localGate(tree)
	v := f.pass()
	if v.Unfinished != 1 || v.HostCleanup[0].Hold != "recheck empty inventory" {
		t.Fatal(v.HostCleanup)
	}
	f.publish()
	pin := filepath.Join(f.a.root, (hostTask{status: v.HostCleanup[0]}).file("binding"))
	mt.Must(t, os.Rename(pin, pin+".saved"))
	b.ExpectAbsent = false
	b.Registration = &domain.MaintenanceRegistration{Scope: b.Scope, Checkout: "local", Clone: "replacement", Root: "root", Worktree: "tree", Revision: 2}
	f.put("registrations/"+string(b.Grant), b)
	_, err := f.a.Begin(t.Context(), o)
	mt.Must(t, err)
	if _, err = os.Stat(pin); !os.IsNotExist(err) {
		t.Fatal("replay replaced missing binding", err)
	}
	if v = f.pass(); v.Unfinished != 1 || v.HostCleanup[0].State != "pending" {
		t.Fatal(v.HostCleanup)
	}
}

func TestCleanupAdoptsTransferBeforeDiscovery(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	b := f.registerCheckout(namedTestHost, "offline", domain.FastForwardLocalBase, true)
	episode, err := engine.AutomationEpisode(b.Scope.Scope.RepositoryID, domain.MergeCleanup, 19, servedTipB)
	mt.Must(t, err)
	key := delegationID(t, hostTarget{episode, namedTestHost, "offline", domain.FastForwardLocalBase})
	f.handover.Confirmed = []domain.Digest{key}
	f.adoptManual(servedTipA, servedTipB)
	if v := f.run("inspect"); v.Unfinished != 0 || v.HostCleanup[0].State != "confirmed" {
		t.Fatal(v.HostCleanup)
	}
}

func TestCleanupOrdersLocalOperations(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	prune := f.registerCheckout(domain.DaemonHostID, "local", domain.PruneLocalRef, true)
	remove := f.registerCheckout(domain.DaemonHostID, "local", domain.RemoveCheckout, true)
	base := f.registerCheckout(domain.DaemonHostID, "local", domain.FastForwardLocalBase, true)
	tree := mt.New(t, *remove.Registration, true)
	tree.Proof.UID, tree.Proof.Account = remove.Scope.UID, remove.Scope.Name
	tree.Git(t, "repo", "update-ref", "refs/heads/main", tree.Target, tree.Old)
	o := f.adoptManual(tree.Head, tree.Target)
	m := f.cleanup(o)
	registry := &cleanupRegistry{root: t.TempDir(), inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{tree.Registration}}}
	m.local = registry.localGate(tree)
	f.authorizeMaintenance(o, tree, f.decision.Grants[2])
	if v := f.pass(); v.Unfinished != 2 || v.Uncertain != 0 || v.HostCleanup[1].State != "confirmed" || registry.call.Intent.Grant != remove.Grant {
		t.Fatal(v.HostCleanup)
	}
	bind := func(b hostBinding) {
		tree.Registration, tree.Proof.Registration = *b.Registration, *b.Registration
		registry.inventory.Registrations = []domain.MaintenanceRegistration{tree.Registration}
	}
	bind(prune)
	f.authorizeMaintenance(o, tree, f.decision.Grants[1])
	if v := f.pass(); v.Unfinished != 1 || v.Uncertain != 0 || registry.call.Intent.Grant != prune.Grant {
		t.Fatal(v.HostCleanup)
	}
	if _, err := os.Stat(tree.Root + "/repo/.git/refs/heads/change"); !os.IsNotExist(err) {
		t.Fatal("prune did not remove branch")
	}
	bind(base)
	if v := f.pass(); v.Unfinished != 0 || v.HostCleanup[2].State != "already current" || registry.call.Intent.Grant != prune.Grant {
		t.Fatal(v.HostCleanup)
	}
	f.restartCleanup()
	if v := f.run("inspect"); v.Unfinished != 0 {
		t.Fatal(v.HostCleanup)
	}
}

func TestCleanupPreservesDirtyLocalCheckout(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	b := f.registerCheckout(domain.DaemonHostID, "local", domain.RemoveCheckout, true)
	other := f.registerCheckout(domain.DaemonHostID, "other", domain.RemoveCheckout, true)
	tree := mt.New(t, *b.Registration, true)
	tree.Proof.UID, tree.Proof.Account = b.Scope.UID, b.Scope.Name
	tree.Write(t, "tree/untracked", "retain")
	o := f.adoptManual(tree.Head, tree.Target)
	m := f.cleanup(o)
	registry := &cleanupRegistry{root: t.TempDir(), inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{tree.Registration}}}
	m.local = registry.localGate(tree)
	f.authorizeMaintenance(o, tree, f.decision.Grants[1])
	if v := f.pass(); v.Uncertain != 1 || v.Unfinished != 2 || registry.call.Intent.Number != 1 {
		t.Fatal(v.HostCleanup)
	}
	data, err := os.ReadFile(tree.Root + "/tree/untracked")
	mt.Must(t, err)
	if string(data) != "retain" || tree.Git(t, "repo", "rev-parse", "change") != tree.Head {
		t.Fatal("changed dirty work")
	}
	first := registry.call
	second := mt.New(t, *other.Registration, true)
	second.Proof.UID, second.Proof.Account = other.Scope.UID, other.Scope.Name
	second.Write(t, "tree/other", "keep")
	second.Git(t, "repo", "fetch", "--no-tags", tree.Root+"/repo", "change")
	second.Git(t, "repo", "update-ref", "refs/heads/change", tree.Head)
	second.Head, second.Target = tree.Head, tree.Target
	registry.inventory.Registrations = []domain.MaintenanceRegistration{second.Registration}
	m.local.Operations = second.Executor()
	f.authorizeMaintenance(o, second, f.decision.Grants[2])
	if v := f.pass(); v.Uncertain != 2 {
		t.Fatal(v.HostCleanup)
	}
	for _, call := range []domain.MaintenanceApply{first, registry.call} {
		r := domain.AutomationReceipt{Attempt: call.Attempt, Payload: call.Intent.Payload, Observed: f.now, Absence: new(delegationID(t, "verified no change"))}
		if call.Attempt == first.Attempt {
			r.Payload = delegationID(t, "wrong payload")
		}
		msg, err := json.Marshal(r)
		mt.Must(t, err)
		f.put("receipts/"+contentaddr.Hex(string(r.Attempt)), observedAutomation{Receipt: r, Signature: ed25519.Sign(f.admin, msg)})
	}
	if err = f.a.Recover(t.Context(), o.Event.Scope); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal(err)
	}
	if v := f.run("inspect"); v.Uncertain != 1 || v.HostCleanup[0].Attempt != first.Attempt || v.HostCleanup[1].Attempt != "" {
		t.Fatal(v.HostCleanup)
	}
}

func (f *delegationFixture) retire(s hostCleanupStatus, target hostTarget) {
	d := retirement{Target: target, Actor: "operator", Reason: "host retired"}
	msg, err := json.Marshal(d)
	mt.Must(f.t, err)
	f.put((hostTask{status: s}).file("decision"), signedRetirement{Decision: d, Signature: ed25519.Sign(f.admin, msg)})
}

func TestCleanupDiscoveryAndRetirement(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	b := f.registerCheckout(domain.DaemonHostID, "known", domain.RemoveCheckout, true)
	f.registerCheckout(domain.DaemonHostID, "other", domain.RemoveCheckout, true)
	f.registerCheckout(domain.DaemonHostID, "empty", domain.PruneLocalRef, false)
	missing := f.registerCheckout(domain.DaemonHostID, "missing", domain.PruneLocalRef, false)
	missing.ExpectAbsent = false
	f.put("registrations/"+string(missing.Grant), missing)
	o := f.adoptManual(servedTipA, servedTipB)
	changed := b
	changed.Registration = new(*b.Registration)
	changed.Registration.Revision++
	f.put("registrations/"+string(b.Grant), changed)
	f.restartCleanup()
	m := f.cleanup(o)
	r := &cleanupRegistry{inventory: domain.MaintenanceDiscovery{Registrations: []domain.MaintenanceRegistration{}}}
	tree := mt.New(t, *b.Registration, true)
	m.local = r.localGate(tree)
	if v := f.pass(); v.Unfinished != 4 || len(v.HostCleanup) != 4 || v.HostCleanup[0].Hold != "check enrollment, registration and grant" {
		t.Fatal(v)
	}
	f.put("registrations/"+string(b.Grant), b)
	r.inventory.Complete = true
	v := f.pass()
	if v.Unfinished != 3 || v.HostCleanup[2].State != "no match" || v.HostCleanup[3].State != "pending" {
		t.Fatal(v.HostCleanup)
	}
	reg := *b.Registration
	reg.Revision++
	r.inventory.Registrations = []domain.MaintenanceRegistration{reg}
	f.retire(v.HostCleanup[1], v.HostCleanup[0].hostTarget)
	if v = f.pass(); v.Unfinished != 3 || v.HostCleanup[0].Hold != "restore the registered checkout" {
		t.Fatal(v.HostCleanup)
	}
	f.retire(v.HostCleanup[1], v.HostCleanup[1].hostTarget)
	f.pass()
	f.restartCleanup()
	if v = f.run("drain"); v.Unfinished != 2 || v.HostCleanup[1].State != "retired" || v.HostCleanup[1].Actor != "operator" {
		t.Fatal(v.HostCleanup)
	}
	f.consent.Enrollment.Holder.Scope.Project = "alias"
	f.publish()
	if v = f.run("inspect"); v.Unfinished != 2 || v.HostCleanup[1].State != "retired" {
		t.Fatal("alias lost retirement", v.HostCleanup)
	}
	task := hostTask{status: v.HostCleanup[1]}
	archive := filepath.Join(f.a.root, task.file("retired"))
	mt.Must(t, os.Rename(archive, archive+".saved"))
	mt.Must(t, os.Symlink(filepath.Base(archive), archive))
	if v = f.run("inspect"); v.HostCleanup[1].Hold != "verify archived retirement" {
		t.Fatal("unreadable archive treated as absent", v.HostCleanup)
	}
}

func TestCleanupReconnectAfterRestart(t *testing.T) {
	t.Parallel()
	f := newRoleDelegation(t, domain.MergeCleanup)
	b := f.registerCheckout(namedTestHost, "remote", domain.FastForwardLocalBase, true)
	f.registerCheckout(domain.DaemonHostID, "local", domain.RemoveCheckout, false)
	tree := mt.New(t, *b.Registration, false)
	tree.Write(t, "tree/untracked", "keep")
	o := f.adoptManual(tree.Head, tree.Target)
	f.authorizeMaintenance(o, tree, f.decision.Grants[1])
	if v := f.run("inspect"); v.Unfinished != 2 {
		t.Fatal(v.HostCleanup)
	}
	f.restartCleanup()
	m := f.cleanup(o)
	local := &cleanupRegistry{inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{}}}
	m.local = local.localGate(tree)
	if v := f.pass(); v.Unfinished != 1 || v.HostCleanup[1].State != "no match" {
		t.Fatal(v.HostCleanup)
	}
	remote := &cleanupRegistry{root: t.TempDir(), inventory: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{tree.Registration}}}
	var receipt domain.AutomationReceipt
	calls := 0
	send := func(ctx context.Context, q domain.MaintenanceRequest, auth cordonhost.MaintenanceAuthority) (domain.MaintenanceResult, error) {
		var r domain.MaintenanceResult
		var err error
		switch {
		case q.Discover:
			r.Discovery = &remote.inventory
		case q.Inspect != nil:
			i, e := tree.Executor().Inspect(ctx, *q.Inspect)
			r.Inspection, err = &i, e
		default:
			var p cordonhost.MaintenanceProof
			err = auth.(cordonhost.MaintenanceDispatch).StartMaintenance(func() error {
				var e error
				p, e = auth.Current(ctx, q.Apply.Attempt)
				return e
			})
			if err != nil {
				return r, err
			}
			calls++
			if err = remote.AdmitOnce(ctx, *q.Apply); err != nil {
				return r, err
			}
			out, e := tree.Executor().CompareAndApply(ctx, *q.Apply, p.VerifiedBundle)
			if e != nil {
				return r, e
			}
			receipt = domain.AutomationReceipt{Attempt: out.Attempt, Payload: out.Payload, Observed: f.now, Cleanup: &domain.CleanupReceipt{Host: q.Scope.Host, Maintenance: &out, Evidence: out.Evidence}}
			r.Outcome = new(out)
			r.Outcome.ResultOID = tree.Old
		}
		return r, err
	}
	host := domain.ExecutionHost{ID: namedTestHost, Name: "fixture", Reach: b.Reach, RunAccount: f.decision.Grants[1].Host.Account}
	m.named = &namedHosts{observers: map[domain.ExecutionHostID]*hostObserver{namedTestHost: {maintenanceReach: host.Reach, maintenance: namedMaintenance(host, send)}}}
	m.fetch = func(context.Context, domain.PullMergeFact, string) (*domain.MaintenanceBundle, []byte, error) {
		return mt.Bundle(tree.Old, tree.Bundle), []byte("corrupt"), nil
	}
	if v := f.pass(); v.Unfinished != 1 || v.Uncertain != 0 || calls != 0 || tree.Git(t, "repo", "rev-parse", "main") != tree.Old {
		t.Fatal(v.HostCleanup)
	}
	m.fetch = func(context.Context, domain.PullMergeFact, string) (*domain.MaintenanceBundle, []byte, error) {
		return mt.Bundle(tree.Old, tree.Bundle), tree.Bundle, nil
	}
	v := f.pass()
	if v.Uncertain != 1 || calls != 1 || receipt.Cleanup == nil || tree.Git(t, "repo", "rev-parse", "main") != tree.Target || tree.Git(t, "repo", "rev-parse", "change") != tree.Head {
		t.Fatal(v.HostCleanup, calls)
	}
	data, err := os.ReadFile(tree.Root + "/tree/untracked")
	mt.Must(t, err)
	if string(data) != "keep" {
		t.Fatal("lost sibling")
	}
	f.retire(v.HostCleanup[0], v.HostCleanup[0].hostTarget)
	f.restartCleanup()
	f.a.maintenance = m
	if v = f.pass(); v.Uncertain != 1 || calls != 1 {
		t.Fatal("replayed or retired lost response", v.HostCleanup)
	}
	f.run("revoke")
	record := func(r domain.AutomationReceipt) {
		msg, err := json.Marshal(r)
		mt.Must(t, err)
		f.put("receipts/"+contentaddr.Hex(string(receipt.Attempt)), observedAutomation{Receipt: r, Signature: ed25519.Sign(f.admin, msg)})
	}
	bad := receipt
	bad.Payload = delegationID(t, "altered")
	record(bad)
	if !errors.Is(f.a.Recover(t.Context(), o.Event.Scope), domain.ErrAutomationDenied) {
		t.Fatal("accepted wrong payload")
	}
	record(receipt)
	f.restartCleanup()
	f.a.maintenance = m
	if v = f.pass(); !v.Revoked || v.Unfinished != 0 || v.Uncertain != 0 || calls != 1 || v.HostCleanup[0].State != "confirmed" || f.sent != 0 {
		t.Fatal(v.HostCleanup)
	}
}
