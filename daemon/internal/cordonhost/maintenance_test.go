package cordonhost

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mt "github.com/freeside-ai/freeside/daemon/internal/checkoutmaintenance/maintenancetest"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type maintenanceFixture struct {
	q         domain.MaintenanceRequest
	proof     MaintenanceProof
	discovery domain.MaintenanceDiscovery
	admitted  domain.Digest
	missing   bool
	used      atomic.Bool
	calls     atomic.Int32
}

func (f *maintenanceFixture) StartMaintenance(send func() error) error { return send() }

func (f *maintenanceFixture) Current(context.Context, domain.Digest) (MaintenanceProof, error) {
	return f.proof, nil
}

func (f *maintenanceFixture) Discover(context.Context, domain.MaintenanceScope) (domain.MaintenanceDiscovery, error) {
	return f.discovery, nil
}

func (f *maintenanceFixture) AdmitOnce(_ context.Context, a domain.MaintenanceApply) error {
	if a.Attempt != f.admitted || a.Generation != f.proof.Grant.Holder.Generation || f.used.Swap(true) {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (f *maintenanceFixture) Inspect(context.Context, domain.MaintenanceProbe) (domain.MaintenanceInspection, error) {
	return domain.MaintenanceInspection{
		Head: domain.MaintenanceRef{Absent: true},
		Base: domain.MaintenanceRef{OID: f.q.Apply.Effect.Maintenance.Base.Old},
	}, nil
}

func (f *maintenanceFixture) HasPrerequisites(_ context.Context, _ domain.MaintenanceRegistration, oids []string) (bool, error) {
	return !f.missing && slices.Equal(oids, f.q.Bundle().Prerequisites), nil
}

func (f *maintenanceFixture) CompareAndApply(_ context.Context, a domain.MaintenanceApply, data []byte) (domain.MaintenanceOutcome, error) {
	f.calls.Add(1)
	if !slices.Equal(data, f.proof.VerifiedBundle) {
		return domain.MaintenanceOutcome{}, ErrProtocol
	}
	return domain.MaintenanceOutcome{Attempt: a.Attempt, Payload: a.Intent.Payload, Status: domain.MaintenanceCompleted, Evidence: digestOf("proof"), ResultOID: a.Effect.Maintenance.Base.Target}, nil
}

func maintenanceTestAccount() (Account, error) {
	return Account{Name: "run", UID: 501}, nil
}

func (f *maintenanceFixture) gate() *MaintenanceGate {
	return &MaintenanceGate{Host: f.q.Scope.Host, Registry: f, Operations: f, LookupAccount: maintenanceTestAccount}
}

func maintenanceCase(t *testing.T, id domain.ExecutionHostID) *maintenanceFixture {
	t.Helper()
	account, _ := maintenanceTestAccount()
	d := digestOf("proof")
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	head, old, target := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	scope := domain.AutomationScope{Role: domain.MergeCleanup, Project: "proj", RepositoryID: 12}
	s := domain.MaintenanceScope{Scope: scope, Host: id, Name: account.Name, UID: account.UID, Action: domain.FastForwardLocalBase}
	reg := domain.MaintenanceRegistration{Scope: s, Checkout: "work", Revision: 1, Root: "root", Clone: "clone", Worktree: "tree"}
	host := &domain.AutomationHost{ID: id, Account: domain.HostRunAccount{Name: &account.Name}, Checkout: reg.Checkout}
	if id == domain.DaemonHostID {
		host.Account = domain.HostRunAccount{DaemonOwner: true}
	}
	holder := domain.AutomationHolder{Scope: scope, OwnerID: 1, Operator: "owner", Installation: "machine", Generation: 2, AppID: 3, BotID: 4, AppInstallationID: 5}
	bounds := domain.AutomationBounds{Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d, Lineage: d, Capabilities: d, Constructor: 1}
	g := domain.AutomationGrant{Holder: holder, Bounds: bounds, Host: host, Action: s.Action, ValidFrom: now, ValidUntil: now.Add(time.Hour), Uses: 1, Concurrency: 1, Attempts: 1, Backoff: time.Minute}
	grant, err := g.ID()
	if err != nil {
		t.Fatal(err)
	}
	digest := func(v any) domain.Digest {
		got, err := domain.AutomationDigest(v)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	pin := domain.AutomationSnapshot{Holder: holder, Revision: 1, Build: d, Lineage: d, Evaluator: d, Facts: d, Capabilities: d, Grants: []domain.AutomationGrantID{grant}}
	fact := &domain.PullMergeFact{Repo: "org/repo", RepositoryID: 12, PRNumber: 1, State: domain.PullRequestClosed, Merged: true, BaseRef: "refs/heads/main", HeadSHA: head, MergeCommitSHA: target, ObservedAt: now}
	o := domain.AutomationOccurrence{
		Snapshot: digest(pin), Event: domain.AutomationEvent{Scope: scope, ID: "event", PR: 1, Position: 1, At: now, Kind: domain.MergeObserved, Merge: fact},
		Cleanup: &domain.CleanupArtifact{HeadRepositoryID: 12, HeadRef: "refs/heads/change", ClosingIssues: []int{}, Proof: d},
	}
	data := strings.Repeat("x", streamChunk+1)
	bundle := &domain.MaintenanceBundle{Prerequisites: []string{old}, Bytes: int64(len(data)), Digest: digestOf(data)}
	m := &domain.MaintenanceComparison{Registration: reg, HeadRef: o.Cleanup.HeadRef, BaseRef: fact.BaseRef, MergeCommit: target, Base: &domain.MaintenanceBase{Old: old, Target: target, Bundle: bundle}}
	e := domain.AutomationEffect{Occurrence: digest(o), Head: head, Action: s.Action, Host: host, Branch: new(fact.BaseRef), Maintenance: m}
	key, err := e.Key()
	if err != nil {
		t.Fatal(err)
	}
	i := domain.AutomationIntent{Obligation: key, Payload: digest(e), Grant: grant, ControlRevision: 1, Epoch: 1, Fence: 2, Number: 1, Started: now}
	live := domain.AutomationProof{ControlRevision: 1, Designation: holder, Consent: holder, Machine: holder, Bounds: bounds, AdmittedSnapshot: o.Snapshot, InstalledBuild: d, AuthorizedEffect: i.Payload, Grant: grant, Host: host, Now: now, Epoch: 1, Fence: 2, Supported: true}
	proof := MaintenanceProof{Control: domain.AutomationControl{Designation: holder, Consent: holder, Revision: 1, Enabled: true}, Snapshot: pin, Grant: g, Occurrence: o, Intent: i, Live: live, VerifiedBundle: []byte(data)}
	q := domain.MaintenanceRequest{Scope: s, Apply: &domain.MaintenanceApply{Effect: e, Intent: i, Attempt: digest(i), Generation: holder.Generation}}
	return &maintenanceFixture{q: q, proof: proof, discovery: domain.MaintenanceDiscovery{Complete: true, Registrations: []domain.MaintenanceRegistration{reg}}, admitted: digest(i)}
}

func (f *maintenanceFixture) bindCheckout(t *testing.T, tree *mt.Fixture, missing bool, number int) {
	t.Helper()
	digest := func(v any) domain.Digest {
		d, err := domain.AutomationDigest(v)
		mt.Must(t, err)
		return d
	}
	a := f.q.Apply
	m := a.Effect.Maintenance
	fact := f.proof.Occurrence.Event.Merge
	fact.HeadSHA, fact.MergeCommitSHA = tree.Head, tree.Target
	a.Effect.Head, m.MergeCommit = tree.Head, tree.Target
	m.Base.Old, m.Base.Target = tree.Old, tree.Target
	if f.q.Scope.Host == domain.DaemonHostID {
		m.Base.Bundle, f.proof.VerifiedBundle = nil, nil
	} else {
		m.Base.Bundle = mt.Bundle(tree.Old, tree.Bundle)
		f.proof.VerifiedBundle = tree.Bundle
		if missing {
			m.Base.Bundle.Prerequisites = append(m.Base.Bundle.Prerequisites, strings.Repeat("1", 40))
			slices.Sort(m.Base.Bundle.Prerequisites)
		}
	}
	a.Effect.Occurrence = digest(f.proof.Occurrence)
	key, err := a.Effect.Key()
	mt.Must(t, err)
	a.Intent.Obligation, a.Intent.Payload, a.Intent.Number = key, digest(a.Effect), number
	a.Attempt = digest(a.Intent)
	f.proof.Live.AuthorizedEffect, f.proof.Intent, f.admitted = a.Intent.Payload, a.Intent, a.Attempt
	mt.Must(t, f.q.Validate())
}

func TestMaintenanceGateUsesRegisteredGitCheckout(t *testing.T) {
	t.Parallel()
	for _, id := range []domain.ExecutionHostID{domain.DaemonHostID, "mac"} {
		f := maintenanceCase(t, id)
		tree := mt.New(t, f.discovery.Registrations[0], id == domain.DaemonHostID)
		idle := tree.Git(t, "repo", "rev-parse", "idle")
		var server *Server
		runFor := func(f *maintenanceFixture) func(context.Context, domain.MaintenanceRequest, MaintenanceAuthority) (domain.MaintenanceResult, error) {
			g := f.gate()
			g.Operations = tree.Executor()
			if id == domain.DaemonHostID {
				return g.Local
			}
			s := serveWithGate(t, "build", maintenanceAccount(f.q), g, &fakeServed{digest: digestOf("config")})
			server = s.server
			return newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{}).Maintenance
		}
		run := runFor(f)
		probe := domain.MaintenanceRequest{Scope: f.q.Scope, Inspect: &domain.MaintenanceProbe{Registration: tree.Registration, HeadRef: "refs/heads/gone", BaseRef: "refs/heads/main", Target: tree.Target}}
		before, err := os.ReadFile(tree.Root + "/repo/.git/worktrees/tree/index")
		mt.Must(t, err)
		result, err := run(t.Context(), probe, nil)
		mt.Must(t, err)
		after, err := os.ReadFile(tree.Root + "/repo/.git/worktrees/tree/index")
		mt.Must(t, err)
		i := result.Inspection
		if !i.Head.Absent || i.Base.OID != tree.Old || i.TargetPresent != (id == domain.DaemonHostID) || f.used.Load() || !slices.Equal(before, after) {
			t.Fatal(id, i)
		}
		if id != domain.DaemonHostID {
			f.bindCheckout(t, tree, true, 1)
			if _, err = run(t.Context(), f.q, f); err == nil || f.used.Load() {
				t.Fatal("missing prerequisite consumed attempt")
			}
		}
		f.bindCheckout(t, tree, false, 1)
		tree.Check = func() error {
			if f.used.Load() {
				return domain.ErrAutomationDenied
			}
			return nil
		}
		if _, err = run(t.Context(), f.q, f); err == nil || !f.used.Load() || tree.Git(t, "repo", "rev-parse", "main") != tree.Old {
			t.Fatal("lost authority", id, err)
		}
		if server != nil {
			server.Close()
		}
		tree.Check = nil
		for n, status := range []domain.MaintenanceStatus{domain.MaintenanceCompleted, domain.MaintenanceAlreadyComplete} {
			f = maintenanceCase(t, id)
			f.bindCheckout(t, tree, false, n+2)
			run = runFor(f)
			result, err = run(t.Context(), f.q, f)
			if err != nil || result.Outcome.Status != status || !result.Outcome.Settles(f.q.Apply.Effect, f.admitted) || tree.Git(t, "repo", "rev-parse", "main") != tree.Target || tree.Git(t, "repo", "rev-parse", "idle") != idle {
				t.Fatal(id, result, err)
			}
			if _, err = run(t.Context(), f.q, f); err == nil {
				t.Fatal("duplicate admitted")
			}
		}
	}
}

func (f *maintenanceFixture) client(t *testing.T) *Client {
	t.Helper()
	s := serveWithGate(t, "build", maintenanceAccount(f.q), f.gate(), &fakeServed{digest: digestOf("config")})
	return newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
}

func TestMaintenanceOnlyCurrentAttemptOnce(t *testing.T) {
	t.Parallel()
	for _, id := range []domain.ExecutionHostID{domain.DaemonHostID, "mac"} {
		f := maintenanceCase(t, id)
		run := f.gate().Local
		if id != domain.DaemonHostID {
			run = f.client(t).Maintenance
		}
		result, err := run(t.Context(), f.q, f)
		if err != nil || !result.Matches(f.q) || !result.Outcome.Settles(f.q.Apply.Effect, f.admitted) {
			t.Fatalf("%s: %+v %v", id, result, err)
		}
		if _, err := run(t.Context(), f.q, f); err == nil || f.calls.Load() != 1 {
			t.Fatal("attempt replayed", id)
		}
	}
}

func TestMaintenanceChecksActualAccount(t *testing.T) {
	t.Parallel()
	f := maintenanceCase(t, domain.DaemonHostID)
	g := f.gate()
	for _, actual := range []Account{{Name: "run", UID: 502}, {Name: "other", UID: 501}, {Name: "root", UID: 0}} {
		g.LookupAccount = func() (Account, error) { return actual, nil }
		if _, err := g.Local(t.Context(), f.q, f); err == nil || f.used.Load() {
			t.Fatalf("admitted wrong run account %+v", actual)
		}
	}
}

func TestMaintenanceRequiresRegisteredCheckoutAndCurrentProof(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*maintenanceFixture){
		"account":  func(f *maintenanceFixture) { f.q.Scope.Name += "x" },
		"UID":      func(f *maintenanceFixture) { f.q.Scope.UID++ },
		"host":     func(f *maintenanceFixture) { f.q.Scope.Host = "other" },
		"repo":     func(f *maintenanceFixture) { f.discovery.Registrations[0].Scope.Scope.RepositoryID++ },
		"project":  func(f *maintenanceFixture) { f.discovery.Registrations[0].Scope.Scope.Project = "other" },
		"root":     func(f *maintenanceFixture) { f.discovery.Registrations[0].Root = "other" },
		"clone":    func(f *maintenanceFixture) { f.discovery.Registrations[0].Clone = "other" },
		"tree":     func(f *maintenanceFixture) { f.discovery.Registrations[0].Worktree = "other" },
		"path":     func(f *maintenanceFixture) { f.discovery.Registrations[0].Checkout = "../other" },
		"revision": func(f *maintenanceFixture) { f.discovery.Registrations[0].Revision++ },
		"unknown":  func(f *maintenanceFixture) { f.q.Scope.Action = "shell" },
		"branch":   func(f *maintenanceFixture) { *f.q.Apply.Effect.Branch = "refs/heads/other" },
		"old":      func(f *maintenanceFixture) { f.q.Apply.Effect.Maintenance.Base.Old = f.q.Apply.Effect.Head },
		"target":   func(f *maintenanceFixture) { f.q.Apply.Effect.Maintenance.Base.Target = f.q.Apply.Effect.Head },
		"foreign head": func(f *maintenanceFixture) {
			a := f.q.Apply
			a.Effect.Head = strings.Repeat("d", 40)
			var err error
			a.Intent.Payload, err = domain.AutomationDigest(a.Effect)
			if err != nil {
				t.Fatal(err)
			}
			a.Attempt, err = domain.AutomationDigest(a.Intent)
			if err != nil {
				t.Fatal(err)
			}
			f.proof.Intent = a.Intent
			f.proof.Live.AuthorizedEffect = a.Intent.Payload
			f.admitted = a.Attempt
		},
		"deleted":      func(f *maintenanceFixture) { f.proof.Grant.Action = domain.RemoveCheckout },
		"grant":        func(f *maintenanceFixture) { f.proof.Live.Grant = domain.AutomationGrantID(digestOf("other")) },
		"generation":   func(f *maintenanceFixture) { f.q.Apply.Generation++ },
		"superseded":   func(f *maintenanceFixture) { f.admitted = digestOf("later") },
		"attempt":      func(f *maintenanceFixture) { f.proof.Intent.Number++ },
		"control":      func(f *maintenanceFixture) { f.proof.Control.Paused = true },
		"epoch":        func(f *maintenanceFixture) { f.proof.Live.Epoch++ },
		"fence":        func(f *maintenanceFixture) { f.proof.Live.Fence++ },
		"prerequisite": func(f *maintenanceFixture) { f.missing = true },
		"substituted":  func(f *maintenanceFixture) { f.proof.VerifiedBundle[0]++ },
		"short":        func(f *maintenanceFixture) { f.proof.VerifiedBundle = f.proof.VerifiedBundle[:1] },
	} {
		f := maintenanceCase(t, domain.DaemonHostID)
		change(f)
		if _, err := f.gate().Local(t.Context(), f.q, f); err == nil || f.calls.Load() != 0 {
			t.Error(name)
		}
	}
}

func TestMaintenanceDiscoveryAndDryInspection(t *testing.T) {
	t.Parallel()
	f := maintenanceCase(t, domain.DaemonHostID)
	a := f.discovery.Registrations[0]
	b := a
	b.Checkout, b.Clone, b.Worktree = "second", "clone2", "tree2"
	c := b
	c.Checkout, c.Worktree = "third", "tree3"
	q := domain.MaintenanceRequest{Scope: f.q.Scope, Discover: true}
	run := f.gate().Local
	for _, d := range []domain.MaintenanceDiscovery{
		{Complete: true, Registrations: []domain.MaintenanceRegistration{}},
		{Complete: false, Registrations: []domain.MaintenanceRegistration{a}},
		{Complete: true, Registrations: []domain.MaintenanceRegistration{a, b, c}},
	} {
		f.discovery = d
		got, err := run(t.Context(), q, nil)
		if err != nil || got.Discovery.Complete != d.Complete || !slices.Equal(got.Discovery.Registrations, d.Registrations) {
			t.Fatal(err)
		}
		dry := domain.MaintenanceRequest{Scope: q.Scope, Inspect: &domain.MaintenanceProbe{Registration: a, HeadRef: "refs/heads/topic", BaseRef: "refs/heads/main", Target: f.q.Apply.Effect.Maintenance.Base.Target}}
		_, err = run(t.Context(), dry, nil)
		if (err == nil) != (d.Complete && len(d.Registrations) > 0) {
			t.Fatal("wrong inspection", err)
		}
		dry.Apply = f.q.Apply
		if _, err := run(t.Context(), dry, f); err == nil {
			t.Fatal("mixed request")
		}
	}
	if f.calls.Load() != 0 || f.used.Load() {
		t.Fatal("inspection applied")
	}
}

func TestMaintenanceInspectsBaseWithoutLocalHead(t *testing.T) {
	t.Parallel()
	f := maintenanceCase(t, "mac")
	m := f.q.Apply.Effect.Maintenance
	q := domain.MaintenanceRequest{Scope: f.q.Scope, Inspect: &domain.MaintenanceProbe{
		Registration: m.Registration, HeadRef: m.HeadRef, BaseRef: m.BaseRef, Target: m.Base.Target,
	}}
	result, err := f.client(t).Maintenance(t.Context(), q, nil)
	if err != nil || result.Inspection == nil {
		t.Fatal(err)
	}
	i := result.Inspection
	if !i.Head.Absent || i.Base.OID != m.Base.Old || i.TargetPresent || f.used.Load() {
		t.Fatal("base-only inspection", i)
	}
	i.Head.OID = f.q.Apply.Effect.Head
	if result.Matches(q) {
		t.Fatal("contradictory absence")
	}
	i.Head = domain.MaintenanceRef{}
	if result.Matches(q) {
		t.Fatal("unknown head reported as absent")
	}
}

func TestMaintenanceNegotiatesBeforeWork(t *testing.T) {
	t.Parallel()
	f := maintenanceCase(t, "mac")
	for _, version := range []int{0, maintenanceVersion + 1, maintenanceVersion} {
		account := maintenanceAccount(f.q)
		if version == maintenanceVersion {
			account.UID++
		}
		socket, next := answeringLauncher(t, frame{Kind: kindHello, Hello: &helloBody{
			LauncherBuild: "build", Configurations: cordonedConfiguration(), Account: &account,
			MaintenanceVersion: version, MaintenanceHost: "mac", Challenge: rand.Text(),
		}})
		c := newTestClient(t, socket, "build", &countingSeeder{}, &collectingRecorder{})
		if _, err := c.Maintenance(t.Context(), f.q, f); !errors.Is(err, domain.ErrAutomationUnsupported) || <-next == nil {
			t.Fatal("work sent", version, err)
		}
	}
	c := f.client(t)
	for _, version := range []int{0, maintenanceVersion + 1} {
		cc, err := c.dialVersion(t.Context(), version)
		if err != nil {
			t.Fatal(err)
		}
		cc.close()
		if cc.hello.maintenanceVersion != 0 || cc.hello.challenge != "" {
			t.Fatal("unsupported client negotiated maintenance")
		}
	}
}

func TestMaintenanceNeedsExactReply(t *testing.T) {
	t.Parallel()
	f := maintenanceCase(t, "mac")
	account := maintenanceAccount(f.q)
	q := domain.MaintenanceRequest{Scope: f.q.Scope, Discover: true}
	for _, mode := range []string{"lost", "mismatch", "malformed", "cancel"} {
		ctx, cancel := context.WithCancel(t.Context())
		h := &helloBody{LauncherBuild: "build", Configurations: cordonedConfiguration(), Account: &account, MaintenanceVersion: maintenanceVersion, MaintenanceHost: "mac", Challenge: rand.Text()}
		digest, err := domain.AutomationDigest(maintenanceBody{Challenge: h.Challenge, Request: q})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		socket := launcherWithHello(t, h, func(conn net.Conn) {
			r := chunkReader{r: conn, rules: treeRules{refused: ErrProtocol}}
			if err := r.drain(); err != nil {
				return
			}
			reply := maintenanceResultBody{Request: digest, Result: domain.MaintenanceResult{Discovery: &f.discovery}}
			switch mode {
			case "lost":
				_ = conn.Close()
				return
			case "cancel":
				cancel()
				return
			case "mismatch":
				reply.Request = f.admitted
			case "malformed":
				reply.Result.Outcome = &domain.MaintenanceOutcome{}
			}
			_ = writeFrame(conn, frame{Kind: kindMaintenanceResult, MaintenanceResult: &reply})
		})
		c := newTestClient(t, socket, "build", &countingSeeder{}, &collectingRecorder{})
		got, err := c.Maintenance(ctx, q, nil)
		cancel()
		if err == nil || got.Discovery != nil {
			t.Fatal(mode)
		}
	}
}

func TestMaintenanceTransferRefusesBadFrames(t *testing.T) {
	t.Parallel()
	f := maintenanceCase(t, "mac")
	c := f.client(t)
	for _, mode := range []string{"challenge", "short", "corrupt", "over", "interrupted"} {
		cc, err := c.dialVersion(t.Context(), maintenanceVersion)
		if err != nil {
			t.Fatal(err)
		}
		body := maintenanceBody{Challenge: cc.hello.challenge, Request: f.q}
		data := slices.Clone(f.proof.VerifiedBundle)
		switch mode {
		case "challenge":
			body.Challenge = rand.Text()
		case "short":
			data = data[:1]
		case "corrupt":
			data[0]++
		case "over":
			data = append(data, 1)
		}
		if err := cc.write(frame{Kind: kindMaintenance, Maintenance: &body}); err != nil {
			t.Fatal(err)
		}
		if mode != "challenge" {
			w := chunkWriter{w: cc.conn}
			if _, err := w.Write(data); err != nil && mode != "over" {
				t.Fatal(err)
			}
			if mode == "interrupted" {
				cc.closeWrite()
			} else if err := w.end(); err != nil && mode != "over" {
				t.Fatal(err)
			}
		}
		if _, err := readFrame(cc.conn, false); err == nil {
			t.Fatal(mode)
		}
		cc.close()
	}
	if f.calls.Load() != 0 || f.used.Load() {
		t.Fatal("bad transfer reached apply")
	}
}
