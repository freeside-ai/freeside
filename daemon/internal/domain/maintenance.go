package domain

import (
	"regexp"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func (a AutomationAction) localMaintenance() bool {
	return a == RemoveCheckout || a == PruneLocalRef || a == FastForwardLocalBase
}

var maintenanceID = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)

type MaintenanceScope struct {
	Scope  AutomationScope  `json:"scope"`
	Host   ExecutionHostID  `json:"host"`
	Name   string           `json:"name"`
	UID    int              `json:"uid"`
	Action AutomationAction `json:"action"`
}

func (s MaintenanceScope) valid() bool {
	return s.Scope.Validate() == nil && s.Scope.Role == MergeCleanup && maintenanceID.MatchString(string(s.Scope.Project)) &&
		maintenanceID.MatchString(string(s.Host)) && maintenanceID.MatchString(s.Name) && s.UID > 0 && s.Action.localMaintenance()
}

type MaintenanceRegistration struct {
	Scope    MaintenanceScope `json:"scope"`
	Checkout string           `json:"checkout"`
	Root     string           `json:"root"`
	Clone    string           `json:"clone"`
	Worktree string           `json:"worktree"`
	Revision int64            `json:"revision"`
}

func (r MaintenanceRegistration) valid() bool {
	return r.Scope.valid() && r.Revision > 0 && maintenanceID.MatchString(r.Checkout) && maintenanceID.MatchString(r.Root) &&
		maintenanceID.MatchString(r.Clone) && maintenanceID.MatchString(r.Worktree)
}

const MaxMaintenanceBundleBytes = 16 << 20

type MaintenanceBundle struct {
	Prerequisites []string `json:"prerequisites"`
	Bytes         int64    `json:"bytes"`
	Digest        Digest   `json:"digest"`
}

func (b *MaintenanceBundle) Matches(data []byte) bool {
	if b == nil {
		return data == nil
	}
	return int64(len(data)) == b.Bytes && b.Bytes > 0 && b.Bytes <= MaxMaintenanceBundleBytes && Digest(contentaddr.Sum(data)) == b.Digest
}

type MaintenanceBase struct {
	Old    string             `json:"old"`
	Target string             `json:"target"`
	Bundle *MaintenanceBundle `json:"bundle"`
}

type MaintenanceComparison struct {
	Registration MaintenanceRegistration `json:"registration"`
	HeadRef      string                  `json:"head_ref"`
	BaseRef      string                  `json:"base_ref"`
	MergeCommit  string                  `json:"merge_commit"`
	Base         *MaintenanceBase        `json:"base"`
}

func (m MaintenanceComparison) Matches(o AutomationOccurrence) bool {
	return o.Cleanup != nil && o.Event.Merge != nil && m.Registration.Scope.Scope == o.Event.Scope &&
		o.Cleanup.HeadRepositoryID == o.Event.Scope.RepositoryID && m.HeadRef == o.Cleanup.HeadRef &&
		m.BaseRef == o.Event.Merge.BaseRef && m.MergeCommit == o.Event.Merge.MergeCommitSHA
}

func maintenanceOID(oid string) bool {
	return pathfold.ValidSHA1Hex(oid) && oid != "0000000000000000000000000000000000000000"
}

func (m MaintenanceComparison) valid(e AutomationEffect) bool {
	r := m.Registration
	if !r.valid() || r.Scope.Action != e.Action || r.Scope.Host != e.Host.ID || r.Checkout != e.Host.Checkout ||
		(e.Host.ID != DaemonHostID && (e.Host.Account.DaemonOwner || *e.Host.Account.Name != r.Scope.Name)) ||
		!automationRef(m.HeadRef) || !automationRef(m.BaseRef) || m.HeadRef == m.BaseRef || !maintenanceOID(m.MergeCommit) || !maintenanceOID(e.Head) {
		return false
	}
	if e.Action != FastForwardLocalBase {
		return m.Base == nil && (e.Branch == nil || *e.Branch == m.HeadRef)
	}
	base := m.Base
	if *e.Branch != m.BaseRef || base == nil || !maintenanceOID(base.Old) || !maintenanceOID(base.Target) || base.Old == base.Target {
		return false
	}
	b := base.Bundle
	if b == nil {
		return true
	}
	if b.Bytes <= 0 || b.Bytes > MaxMaintenanceBundleBytes || !automationDigests(b.Digest) || len(b.Prerequisites) == 0 ||
		!slices.Contains(b.Prerequisites, base.Old) {
		return false
	}
	for i, p := range b.Prerequisites {
		if !maintenanceOID(p) || p == base.Target || (i > 0 && p <= b.Prerequisites[i-1]) {
			return false
		}
	}
	return true
}

type MaintenanceApply struct {
	Effect     AutomationEffect `json:"effect"`
	Intent     AutomationIntent `json:"intent"`
	Attempt    Digest           `json:"attempt"`
	Generation int64            `json:"generation"`
}

func (a MaintenanceApply) Validate() error {
	key, err := a.Effect.Key()
	if err != nil || a.Effect.Maintenance == nil || a.Generation < 1 || a.Intent.Validate() != nil || key != a.Intent.Obligation {
		return ErrAutomationDenied
	}
	payload, err := AutomationDigest(a.Effect)
	if err != nil || payload != a.Intent.Payload {
		return ErrAutomationDenied
	}
	id, err := AutomationDigest(a.Intent)
	if err != nil || id != a.Attempt {
		return ErrAutomationDenied
	}
	return nil
}

type MaintenanceProbe struct {
	Registration MaintenanceRegistration `json:"registration"`
	HeadRef      string                  `json:"head_ref"`
	BaseRef      string                  `json:"base_ref"`
	Target       string                  `json:"target"`
}

type MaintenanceRequest struct {
	Scope    MaintenanceScope  `json:"scope"`
	Discover bool              `json:"discover"`
	Inspect  *MaintenanceProbe `json:"inspect"`
	Apply    *MaintenanceApply `json:"apply"`
}

func (q MaintenanceRequest) Validate() error {
	if !q.Scope.valid() {
		return ErrAutomationUnsupported
	}
	switch {
	case q.Discover:
		if q.Inspect == nil && q.Apply == nil {
			return nil
		}
	case q.Inspect != nil:
		p := q.Inspect
		if q.Apply == nil && p.Registration.valid() && p.Registration.Scope == q.Scope &&
			automationRef(p.HeadRef) && automationRef(p.BaseRef) && p.HeadRef != p.BaseRef && maintenanceOID(p.Target) {
			return nil
		}
	case q.Apply != nil:
		if q.Apply.Validate() == nil && q.Apply.Effect.Maintenance.Registration.Scope == q.Scope {
			return nil
		}
	}
	return ErrAutomationDenied
}

func (q MaintenanceRequest) Bundle() *MaintenanceBundle {
	if q.Apply != nil && q.Apply.Effect.Maintenance != nil && q.Apply.Effect.Maintenance.Base != nil {
		return q.Apply.Effect.Maintenance.Base.Bundle
	}
	return nil
}

type MaintenanceDiscovery struct {
	Complete      bool                      `json:"complete"`
	Registrations []MaintenanceRegistration `json:"registrations"`
}

func (d MaintenanceDiscovery) ValidFor(s MaintenanceScope) bool {
	seen := make(map[string]bool)
	for _, r := range d.Registrations {
		if r.Scope != s || !r.valid() || seen[r.Checkout] {
			return false
		}
		seen[r.Checkout] = true
	}
	return d.Registrations != nil
}

type MaintenanceRef struct {
	Absent bool   `json:"absent"`
	OID    string `json:"oid"`
}

func (r MaintenanceRef) valid() bool {
	if r.Absent {
		return r.OID == ""
	}
	return maintenanceOID(r.OID)
}

type MaintenanceInspection struct {
	Head          MaintenanceRef `json:"head"`
	Base          MaintenanceRef `json:"base"`
	TargetPresent bool           `json:"target_present"`
}

type MaintenanceStatus string

const (
	MaintenancePartial         MaintenanceStatus = "partial"
	MaintenancePreserved       MaintenanceStatus = "preserved"
	MaintenanceRefused         MaintenanceStatus = "refused"
	MaintenanceCompleted       MaintenanceStatus = "completed"
	MaintenanceAlreadyComplete MaintenanceStatus = "already_complete"
)

var AllMaintenanceStatuses = []MaintenanceStatus{MaintenancePartial, MaintenancePreserved, MaintenanceRefused, MaintenanceCompleted, MaintenanceAlreadyComplete}

func (s MaintenanceStatus) valid() bool {
	switch s {
	case MaintenancePartial, MaintenancePreserved, MaintenanceRefused, MaintenanceCompleted, MaintenanceAlreadyComplete:
		return true
	default:
		return false
	}
}

type MaintenanceOutcome struct {
	Attempt   Digest            `json:"attempt"`
	Payload   Digest            `json:"payload"`
	Status    MaintenanceStatus `json:"status"`
	Evidence  Digest            `json:"evidence"`
	Absent    bool              `json:"absent"`
	ResultOID string            `json:"result_oid"`
}

func (o MaintenanceOutcome) Settles(e AutomationEffect, attempt Digest) bool {
	if e.Validate() != nil || e.Maintenance == nil || (o.Status != MaintenanceCompleted && o.Status != MaintenanceAlreadyComplete) ||
		!automationDigests(o.Evidence, attempt) || o.Attempt != attempt {
		return false
	}
	payload, err := AutomationDigest(e)
	if err != nil || payload != o.Payload {
		return false
	}
	if b := e.Maintenance.Base; b != nil {
		return !o.Absent && o.ResultOID == b.Target
	}
	return o.Absent && o.ResultOID == ""
}

type MaintenanceResult struct {
	Discovery  *MaintenanceDiscovery  `json:"discovery"`
	Inspection *MaintenanceInspection `json:"inspection"`
	Outcome    *MaintenanceOutcome    `json:"outcome"`
}

func (r MaintenanceResult) Matches(q MaintenanceRequest) bool {
	if q.Validate() != nil || (r.Discovery != nil) != q.Discover || (r.Inspection != nil) != (q.Inspect != nil) || (r.Outcome != nil) != (q.Apply != nil) {
		return false
	}
	if r.Discovery != nil {
		return r.Discovery.ValidFor(q.Scope)
	}
	if i := r.Inspection; i != nil {
		return i.Head.valid() && i.Base.valid()
	}
	o := r.Outcome
	if !o.Status.valid() || o.Attempt != q.Apply.Attempt || o.Payload != q.Apply.Intent.Payload {
		return false
	}
	if o.Status == MaintenanceCompleted || o.Status == MaintenanceAlreadyComplete {
		return o.Settles(q.Apply.Effect, q.Apply.Attempt)
	}
	return !o.Absent && o.ResultOID == "" && (o.Evidence == "" || automationDigests(o.Evidence))
}
