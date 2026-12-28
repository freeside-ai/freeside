package domain_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func TestMaintenanceComparisonAndReceipt(t *testing.T) {
	t.Parallel()
	d := domain.Digest(contentaddr.Sum([]byte("verified")))
	old, target := strings.Repeat("a", 40), strings.Repeat("b", 40)
	scope := domain.MaintenanceScope{Scope: domain.AutomationScope{Project: "project", RepositoryID: 12, Role: domain.MergeCleanup}, Host: "mac", Name: "run", UID: 501, Action: domain.FastForwardLocalBase}
	host := &domain.AutomationHost{ID: "mac", Account: domain.HostRunAccount{Name: new("run")}, Checkout: "work"}
	bundle := &domain.MaintenanceBundle{Prerequisites: []string{old}, Bytes: 8, Digest: d}
	base := &domain.MaintenanceBase{Old: old, Target: target, Bundle: bundle}
	m := &domain.MaintenanceComparison{Registration: domain.MaintenanceRegistration{Scope: scope, Checkout: "work", Root: "root", Clone: "clone", Worktree: "tree", Revision: 1}, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", MergeCommit: target, Base: base}
	e := domain.AutomationEffect{Action: scope.Action, Host: host, Occurrence: d, Head: strings.Repeat("c", 40), Branch: &m.BaseRef, Maintenance: m}
	key, err := e.Key()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := domain.AutomationDigest(e)
	if err != nil {
		t.Fatal(err)
	}
	i := domain.AutomationIntent{Obligation: key, Payload: payload, Grant: domain.AutomationGrantID(d), ControlRevision: 1, Epoch: 2, Fence: 3, Number: 1, Started: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
	attempt, err := domain.AutomationDigest(i)
	if err != nil {
		t.Fatal(err)
	}
	q := domain.MaintenanceRequest{Scope: scope, Apply: &domain.MaintenanceApply{Effect: e, Intent: i, Attempt: attempt, Generation: 4}}
	if err := q.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "maintenance", b)
	o := domain.MaintenanceOutcome{Payload: payload, Attempt: attempt, Status: domain.MaintenanceAlreadyComplete, ResultOID: target, Evidence: d}
	r := domain.AutomationReceipt{Attempt: attempt, Payload: payload, Observed: i.Started, Cleanup: &domain.CleanupReceipt{Host: host.ID, Evidence: d, Maintenance: &o}}
	if !r.Matches(i, e) {
		t.Fatal("exact completion refused")
	}
	for _, status := range []domain.MaintenanceStatus{domain.MaintenancePartial, domain.MaintenancePreserved, domain.MaintenanceRefused, "unknown"} {
		o.Status = status
		o.ResultOID = ""
		if r.Matches(i, e) {
			t.Fatal("settled", status)
		}
		if (domain.MaintenanceResult{Outcome: &o}).Matches(q) != (status != "unknown") {
			t.Fatal(status)
		}
	}
	o.Status = domain.MaintenanceCompleted
	for _, change := range []func(*domain.MaintenanceOutcome){
		func(v *domain.MaintenanceOutcome) { v.Attempt = d }, func(v *domain.MaintenanceOutcome) { v.Payload = d },
		func(v *domain.MaintenanceOutcome) { v.ResultOID = old }, func(v *domain.MaintenanceOutcome) { v.Absent = true },
		func(v *domain.MaintenanceOutcome) { v.Evidence = ""; v.Status = domain.MaintenanceAlreadyComplete },
	} {
		v := o
		v.ResultOID = target
		change(&v)
		r.Cleanup.Maintenance = &v
		if r.Matches(i, e) || (domain.MaintenanceResult{Outcome: &v}).Matches(q) {
			t.Fatal("accepted", v)
		}
	}
	r.Cleanup.Maintenance = nil
	if r.Matches(i, e) {
		t.Fatal("generic receipt settled maintenance")
	}
	for _, change := range []func(){func() { base.Target = e.Head }, func() { bundle.Digest = payload }, func() { m.Registration.Revision++ }} {
		change()
		if got, err := e.Key(); err != nil || got != key || q.Validate() == nil {
			t.Fatal("refreshed comparison reset budget or reused intent")
		}
	}
	bundle.Bytes = domain.MaxMaintenanceBundleBytes
	if e.Validate() != nil {
		t.Fatal("exact limit refused")
	}
	bundle.Bytes++
	if e.Validate() == nil {
		t.Fatal("oversize accepted")
	}
	bundle.Bytes = 8
	bundle.Prerequisites = nil
	if e.Validate() == nil {
		t.Fatal("missing prerequisite accepted")
	}
}

func TestMaintenanceDeletionNeedsAbsenceOfExactTarget(t *testing.T) {
	t.Parallel()
	d := domain.Digest(contentaddr.Sum([]byte("proof")))
	for _, action := range []domain.AutomationAction{domain.RemoveCheckout, domain.PruneLocalRef} {
		s := domain.MaintenanceScope{Scope: domain.AutomationScope{Project: "p", RepositoryID: 1, Role: domain.MergeCleanup}, Host: domain.DaemonHostID, Name: "owner", UID: 501, Action: action}
		m := &domain.MaintenanceComparison{Registration: domain.MaintenanceRegistration{Scope: s, Checkout: "w", Root: "root", Clone: "clone", Worktree: "tree", Revision: 1}, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", MergeCommit: strings.Repeat("a", 40)}
		e := domain.AutomationEffect{Occurrence: d, Action: action, Head: strings.Repeat("b", 40), Host: &domain.AutomationHost{ID: s.Host, Account: domain.HostRunAccount{DaemonOwner: true}, Checkout: "w"}, Maintenance: m}
		if action == domain.PruneLocalRef {
			e.Branch = &m.HeadRef
		}
		payload, err := domain.AutomationDigest(e)
		if err != nil {
			t.Fatal(err)
		}
		result := domain.MaintenanceOutcome{Attempt: d, Payload: payload, Status: domain.MaintenanceCompleted, Evidence: d}
		if result.Settles(e, d) {
			t.Fatal("no absence evidence", action)
		}
		result.Absent = true
		if !result.Settles(e, d) {
			t.Fatal("exact deletion refused", action)
		}
		m.Registration.Revision++
		if result.Settles(e, d) {
			t.Fatal("changed checkout", action)
		}
		m.Base = &domain.MaintenanceBase{}
		if e.Validate() == nil {
			t.Fatal("base update under deletion", action)
		}
	}
}

func TestLegacyCheckoutCannotDispatch(t *testing.T) {
	t.Parallel()
	e := domain.AutomationEffect{Action: domain.RemoveCheckout, Head: strings.Repeat("a", 40), Occurrence: domain.Digest(contentaddr.Sum(nil)), Host: &domain.AutomationHost{ID: "mac", Account: domain.HostRunAccount{Name: new("run")}, Checkout: "work"}}
	key, err := e.Key()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := domain.AutomationDigest(e)
	if err != nil {
		t.Fatal(err)
	}
	i := domain.AutomationIntent{Obligation: key, Payload: payload, Grant: domain.AutomationGrantID(payload), ControlRevision: 1, Epoch: 1, Fence: 1, Number: 1, Started: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
	attempt, err := domain.AutomationDigest(i)
	if err != nil {
		t.Fatal(err)
	}
	if (domain.MaintenanceApply{Effect: e, Intent: i, Attempt: attempt, Generation: 1}).Validate() == nil {
		t.Fatal("legacy dispatch")
	}
	b, err := json.MarshalIndent([]domain.Digest{key, payload}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "legacy_checkout", b)
}
