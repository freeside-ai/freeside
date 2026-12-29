package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func TestAutomationEvidenceAndIntent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	head := strings.Repeat("a", 40)
	tip := strings.Repeat("b", 40)
	proof := domain.Digest(contentaddr.Sum([]byte("proof")))
	scope := domain.AutomationScope{Project: "project", RepositoryID: 123, Role: domain.LandApprovedPRs}
	event := domain.AutomationEvent{
		Scope: scope, ID: "event", PR: 17, Position: 4, At: now, Kind: domain.ApprovalObserved,
		Approval: &domain.AutomationLabelEvent{ActorID: 9, Head: head},
	}
	o := domain.AutomationOccurrence{
		Event: event, Snapshot: proof, Landing: &domain.LandingArtifact{HeadRef: "refs/heads/change", Permission: "write", BaseRef: "refs/heads/main", DeclaredScope: []string{"daemon/"}, OwnerOrder: []int{17, 12}, Proof: proof},
	}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	id, err := domain.AutomationDigest(o)
	if err != nil {
		t.Fatal(err)
	}
	effect := domain.AutomationEffect{
		Occurrence: id, Action: domain.MergePR, Head: head, Merge: &domain.AutomationMerge{BaseRef: o.Landing.BaseRef, Tip: tip},
	}
	key, err := effect.Key()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := domain.AutomationDigest(effect)
	if err != nil {
		t.Fatal(err)
	}
	intent := domain.AutomationIntent{
		Obligation: key, Payload: payload, Grant: domain.AutomationGrantID(proof),
		ControlRevision: 2,
		Epoch:           1, Fence: 3, Number: 1, Cost: 4, Started: now,
	}
	if err := intent.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent([]any{o, effect, intent}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "automation", b)

	retarget := domain.AutomationEffect{
		Occurrence: id, Action: domain.RetargetPR, Head: head,
		Retarget: &domain.AutomationRetarget{Number: 18, Head: tip, OldBaseRef: "refs/heads/change", NewBaseRef: "refs/heads/main"},
	}
	child, err := retarget.Key()
	if err != nil {
		t.Fatal(err)
	}
	b, err = json.MarshalIndent([]any{retarget, child}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "automation_retarget", b)
	for _, change := range []func(*domain.AutomationRetarget){
		func(v *domain.AutomationRetarget) { v.Number = 0 },
		func(v *domain.AutomationRetarget) { v.Head = "" },
		func(v *domain.AutomationRetarget) { v.OldBaseRef = "change" },
		func(v *domain.AutomationRetarget) { v.NewBaseRef = v.OldBaseRef },
	} {
		wrong, payload := retarget, *retarget.Retarget
		change(&payload)
		wrong.Retarget = &payload
		if wrong.Validate() == nil {
			t.Errorf("accepted child retarget %+v", payload)
		}
	}

	bound := *o.Landing
	bound.Binding = &domain.WorkUnitPRBinding{UnitID: "unit", Repo: "a/b", RepositoryID: 123, PRNumber: 17, BaseRef: "main", HeadSHA: head, RecordedAt: now}
	withBinding := o
	withBinding.Landing = &bound
	if err := withBinding.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*domain.AutomationOccurrence){
		func(v *domain.AutomationOccurrence) { v.Event.Kind = "wake" },
		func(v *domain.AutomationOccurrence) { v.Event.Withdrawal = v.Event.Approval },
		func(v *domain.AutomationOccurrence) { v.Event.Approval = nil },
		func(v *domain.AutomationOccurrence) { v.Landing = nil },
		func(v *domain.AutomationOccurrence) { v.Cleanup = &domain.CleanupArtifact{} },
		func(v *domain.AutomationOccurrence) { v.Landing.Permission = "read" },
		func(v *domain.AutomationOccurrence) { v.Landing.DeclaredScope = []string{"src/\xff"} },
		func(v *domain.AutomationOccurrence) {
			v.Landing.Binding = &domain.WorkUnitPRBinding{
				UnitID: "unit", Repo: "a/b", RepositoryID: 124, PRNumber: 17,
				BaseRef: v.Landing.BaseRef, HeadSHA: head, RecordedAt: now,
			}
		},
	} {
		v := o
		a := *o.Landing
		v.Landing = &a
		change(&v)
		if v.Validate() == nil {
			t.Errorf("accepted observation %+v", v)
		}
	}
	for _, a := range []domain.AutomationAction{"add_approval", domain.WithdrawApproval, domain.EditTracker} {
		invalid := effect
		invalid.Action = a
		if invalid.Validate() == nil {
			t.Errorf("allowed %q with merge payload", a)
		}
	}
	effect.Action = "add_approval"
	if !errors.Is(effect.Validate(), domain.ErrAutomationUnsupported) {
		t.Fatal("approval action supported")
	}
	if (domain.AutomationAdvice{CallID: "call", Occurrence: id, Facts: proof, Proposal: strings.Repeat("p", 8193)}).Validate() == nil {
		t.Fatal("unbounded proposal")
	}
	if (domain.AutomationAdvice{CallID: "call", Occurrence: id, Facts: proof, Judgment: strings.Repeat("p", 8191) + "\xc3"}).Validate() == nil {
		t.Fatal("truncated advice")
	}
}

func TestAutomationGrantRequiresCurrentAuthority(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	d := domain.Digest(contentaddr.Sum([]byte("admitted")))
	holder := domain.AutomationHolder{
		Scope:   domain.AutomationScope{Project: "project", RepositoryID: 1, Role: domain.MergeCleanup},
		OwnerID: 2, Operator: "owner", Installation: "machine", Generation: 4,
		AppID: 5, BotID: 6, AppInstallationID: 7,
	}
	host := &domain.AutomationHost{ID: "mac", Account: domain.HostRunAccount{Name: new("agent")}, Checkout: "work"}
	bounds := domain.AutomationBounds{
		Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d,
		Constructor: 1, Lineage: d, Capabilities: d,
	}
	g := domain.AutomationGrant{
		Holder: holder, Action: domain.RemoveCheckout, Host: host,
		Bounds: bounds, ValidFrom: now, ValidUntil: now.Add(time.Hour),
		Uses: 2, Cost: 1, Concurrency: 1, Attempts: 2, Backoff: time.Minute,
	}
	id, err := g.ID()
	if err != nil {
		t.Fatal(err)
	}
	c := domain.AutomationControl{Designation: holder, Consent: holder, Revision: 1, Enabled: true}
	p := domain.AutomationSnapshot{
		Holder: holder, Revision: 1, Build: d, Lineage: d, Evaluator: d,
		Facts: d, Capabilities: d, Grants: []domain.AutomationGrantID{id},
	}
	pin, err := domain.AutomationDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	e := domain.AutomationEffect{Occurrence: d, Action: g.Action, Host: host, Head: strings.Repeat("a", 40)}
	payload, err := domain.AutomationDigest(e)
	if err != nil {
		t.Fatal(err)
	}
	proof := domain.AutomationProof{
		ControlRevision: 1, Designation: holder, Consent: holder,
		Machine: holder, Bounds: bounds, AdmittedSnapshot: pin, InstalledBuild: d,
		AuthorizedEffect: payload, Grant: id, Host: host, Now: now,
		Epoch: 1, Fence: 2, Supported: true,
	}
	if err := g.Match(c, p, e, proof); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*domain.AutomationProof){
		func(v *domain.AutomationProof) { v.Machine = domain.AutomationHolder{} },
		func(v *domain.AutomationProof) { v.Machine.Generation++ },
		func(v *domain.AutomationProof) { v.ControlRevision++ },
		func(v *domain.AutomationProof) { v.Designation.Scope.RepositoryID++ },
		func(v *domain.AutomationProof) { v.Consent.Scope.Role = domain.LandApprovedPRs },
		func(v *domain.AutomationProof) { v.Consent.AppInstallationID++ },
		func(v *domain.AutomationProof) { v.Bounds.Policy = pin },
		func(v *domain.AutomationProof) { v.Bounds.Constructor++ },
		func(v *domain.AutomationProof) {
			v.Host = &domain.AutomationHost{ID: "other", Account: host.Account, Checkout: host.Checkout}
		},
		func(v *domain.AutomationProof) { v.AdmittedSnapshot = d },
		func(v *domain.AutomationProof) { v.InstalledBuild = pin },
		func(v *domain.AutomationProof) { v.Now = g.ValidUntil },
		func(v *domain.AutomationProof) { v.AuthorizedEffect = pin },
		func(v *domain.AutomationProof) { v.Supported = false },
	} {
		v := proof
		change(&v)
		if g.Match(c, p, e, v) == nil {
			t.Errorf("accepted substituted proof %+v", v)
		}
	}
	g.Uses++
	if g.Match(c, p, e, proof) == nil {
		t.Fatal("grant widening retained old identity")
	}
}
