package domain

import (
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type AutomationCIJob struct {
	RunID int64 `json:"run_id"`
	JobID int64 `json:"job_id"`
}

type AutomationRefUpdate struct {
	Ref     string `json:"ref"`
	NewHead string `json:"new_head"`
}

type AutomationMerge struct {
	BaseRef string `json:"base_ref"`
	Tip     string `json:"tip"`
}

type AutomationTrackerEdit struct {
	Number      int    `json:"number"`
	Previous    Digest `json:"previous"`
	Replacement Digest `json:"replacement"`
}

type AutomationRetarget struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	OldBaseRef string `json:"old_base_ref"`
	NewBaseRef string `json:"new_base_ref"`
}

type AutomationEffect struct {
	Occurrence  Digest                 `json:"occurrence"`
	Action      AutomationAction       `json:"action"`
	Head        string                 `json:"head"`
	Job         *AutomationCIJob       `json:"job"`
	Update      *AutomationRefUpdate   `json:"update"`
	Report      *Digest                `json:"report"`
	Merge       *AutomationMerge       `json:"merge"`
	Tracker     *AutomationTrackerEdit `json:"tracker"`
	Branch      *string                `json:"branch"`
	Host        *AutomationHost        `json:"host"`
	Maintenance *MaintenanceComparison `json:"maintenance,omitempty"`
	Retarget    *AutomationRetarget    `json:"retarget,omitempty"`
}

func (e AutomationEffect) Validate() error {
	if !e.Action.valid() {
		return ErrAutomationUnsupported
	}
	if !automationDigests(e.Occurrence) || !pathfold.ValidSHA1Hex(e.Head) {
		return errors.New("invalid effect subject")
	}
	local := e.Action.localMaintenance()
	if (e.Job != nil) != (e.Action == RetryCI) || (e.Update != nil) != (e.Action == UpdatePRRef) ||
		(e.Report != nil) != (e.Action == ReportHandBack) || (e.Merge != nil) != (e.Action == MergePR) ||
		(e.Tracker != nil) != (e.Action == EditTracker) || (e.Retarget != nil) != (e.Action == RetargetPR) || (e.Branch != nil) != (e.Action == RemoveBranch ||
		e.Action == PruneLocalRef || e.Action == FastForwardLocalBase) || (e.Host != nil) != local {
		return errors.New("mismatched effect payload")
	}
	if local && !e.Host.valid() {
		return errors.New("invalid checkout")
	}
	if e.Maintenance != nil && (!local || !e.Maintenance.valid(e)) || e.Action == FastForwardLocalBase && e.Maintenance == nil {
		return ErrAutomationDenied
	}
	switch e.Action {
	case RetryCI:
		if e.Job.RunID < 1 || e.Job.JobID < 1 {
			return errors.New("invalid CI job")
		}
	case UpdatePRRef:
		if !automationRef(e.Update.Ref) || !pathfold.ValidSHA1Hex(e.Update.NewHead) || e.Update.NewHead == e.Head {
			return errors.New("invalid ref update")
		}
	case ReportHandBack:
		if !automationDigests(*e.Report) {
			return errors.New("missing report")
		}
	case MergePR:
		if !automationRef(e.Merge.BaseRef) || !pathfold.ValidSHA1Hex(e.Merge.Tip) {
			return errors.New("invalid merge target")
		}
	case EditTracker:
		if e.Tracker.Number < 1 || !automationDigests(e.Tracker.Previous, e.Tracker.Replacement) {
			return errors.New("invalid tracker edit")
		}
	case RetargetPR:
		if e.Retarget.Number < 1 || !pathfold.ValidSHA1Hex(e.Retarget.Head) || !automationRef(e.Retarget.OldBaseRef) ||
			!automationRef(e.Retarget.NewBaseRef) || e.Retarget.OldBaseRef == e.Retarget.NewBaseRef {
			return errors.New("invalid child retarget")
		}
	case RemoveBranch, PruneLocalRef, FastForwardLocalBase:
		if !automationRef(*e.Branch) {
			return errors.New("invalid branch")
		}
	case WithdrawApproval, MarkRework, ClearRework, RemoveCheckout:
	}
	return nil
}

type automationTarget struct {
	Occurrence Digest           `json:"occurrence"`
	Action     AutomationAction `json:"action"`
	Head       string           `json:"head"`
	Job        *AutomationCIJob `json:"job"`
	Ref        string           `json:"ref"`
	Tracker    int              `json:"tracker"`
	Host       ExecutionHostID  `json:"host"`
	Checkout   string           `json:"checkout"`
	Child      int              `json:"child,omitempty"`
}

func (e AutomationEffect) Key() (Digest, error) {
	if err := e.Validate(); err != nil {
		return "", err
	}
	t := automationTarget{Occurrence: e.Occurrence, Action: e.Action, Job: e.Job}
	if e.Job != nil {
		t.Head = e.Head
	}
	if e.Update != nil {
		t.Ref = e.Update.Ref
		t.Head = e.Head
	}
	if e.Branch != nil {
		t.Ref = *e.Branch
	}
	if e.Tracker != nil {
		t.Tracker = e.Tracker.Number
	}
	if e.Retarget != nil {
		t.Child = e.Retarget.Number
	}
	if e.Host != nil {
		t.Host = e.Host.ID
		t.Checkout = e.Host.Checkout
	}
	return AutomationDigest(t)
}

type AutomationIntent struct {
	Obligation      Digest            `json:"obligation"`
	Payload         Digest            `json:"payload"`
	Grant           AutomationGrantID `json:"grant"`
	ControlRevision int64             `json:"control_revision"`
	Epoch           int64             `json:"epoch"`
	Fence           int64             `json:"fence"`
	Number          int               `json:"number"`
	Cost            int64             `json:"cost"`
	Started         time.Time         `json:"started"`
}

func (i AutomationIntent) Validate() error {
	if !automationDigests(i.Obligation, i.Payload, Digest(i.Grant)) || i.Epoch < 1 || i.Fence < 1 ||
		i.ControlRevision < 1 || i.Number < 1 || i.Cost < 0 || !automationTime(i.Started) {
		return errors.New("invalid automation intent")
	}
	return nil
}

type LandingReceipt struct {
	ResultHead string `json:"result_head"`
	Evidence   Digest `json:"evidence"`
}

type CleanupReceipt struct {
	Maintenance *MaintenanceOutcome `json:"maintenance,omitempty"`
	Evidence    Digest              `json:"evidence"`
	Host        ExecutionHostID     `json:"host"`
}

type AutomationReceipt struct {
	Attempt  Digest          `json:"attempt"`
	Payload  Digest          `json:"payload"`
	Observed time.Time       `json:"observed"`
	Landing  *LandingReceipt `json:"landing"`
	Cleanup  *CleanupReceipt `json:"cleanup"`
	Absence  *Digest         `json:"absence"`
}

func (r AutomationReceipt) Validate() error {
	if !automationDigests(r.Attempt, r.Payload) || !automationTime(r.Observed) {
		return errors.New("invalid receipt")
	}
	switch {
	case r.Absence != nil:
		if !automationDigests(*r.Absence) || r.Landing != nil || r.Cleanup != nil {
			return errors.New("ambiguous absence")
		}
	case r.Landing != nil:
		if r.Cleanup != nil || !automationDigests(r.Landing.Evidence) || !pathfold.ValidSHA1Hex(r.Landing.ResultHead) {
			return errors.New("invalid landing receipt")
		}
	case r.Cleanup != nil:
		if !automationDigests(r.Cleanup.Evidence) {
			return errors.New("invalid cleanup receipt")
		}
	default:
		return errors.New("missing outcome")
	}
	return nil
}

func (r AutomationReceipt) Matches(i AutomationIntent, e AutomationEffect) bool {
	attempt, err := AutomationDigest(i)
	if err != nil || r.Validate() != nil || r.Attempt != attempt || r.Payload != i.Payload || r.Observed.Before(i.Started) {
		return false
	}
	if r.Absence != nil {
		return true
	}
	switch e.Action.Role() {
	case LandApprovedPRs:
		head := e.Head
		if e.Update != nil {
			head = e.Update.NewHead
		}
		return r.Landing != nil && r.Landing.ResultHead == head
	case MergeCleanup:
		var host ExecutionHostID
		if e.Host != nil {
			host = e.Host.ID
		}
		if r.Cleanup == nil || r.Cleanup.Host != host {
			return false
		}
		if e.Maintenance == nil {
			return r.Cleanup.Maintenance == nil
		}
		m := r.Cleanup.Maintenance
		return m != nil && m.Payload == i.Payload && m.Settles(e, attempt) && r.Cleanup.Evidence == m.Evidence
	}
	return false
}
