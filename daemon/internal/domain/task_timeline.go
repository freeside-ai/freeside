package domain

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type TaskEventKind string

const (
	TaskEventCreated                 TaskEventKind = "task_created"
	TaskEventStarted                 TaskEventKind = "task_started"
	TaskEventCompleted               TaskEventKind = "task_completed"
	TaskEventAbandoned               TaskEventKind = "task_abandoned"
	TaskEventOperatorCompleted       TaskEventKind = "task_operator_completed"
	TaskEventStopRequested           TaskEventKind = "stop_requested"
	TaskEventStopped                 TaskEventKind = "task_stopped"
	TaskEventStopFailed              TaskEventKind = "stop_failed"
	TaskEventRunMilestone            TaskEventKind = "run_milestone"
	TaskEventReviewRequested         TaskEventKind = "review_requested"
	TaskEventReviewCompleted         TaskEventKind = "review_completed"
	TaskEventReviewFailed            TaskEventKind = "review_failed"
	TaskEventVerificationRecorded    TaskEventKind = "verification_recorded"
	TaskEventCampaignAllocated       TaskEventKind = "campaign_allocated"
	TaskEventSpecificationApproved   TaskEventKind = "specification_approved"
	TaskEventPROpened                TaskEventKind = "pr_opened"
	TaskEventPRMerged                TaskEventKind = "pr_merged"
	TaskEventExternalReviewReentered TaskEventKind = "external_review_reentered"
	TaskEventTaskLineSet             TaskEventKind = "task_line_set"
	TaskEventSpecifierTriaged        TaskEventKind = "specifier_triaged"
)

var AllTaskEventKinds = []TaskEventKind{
	TaskEventCreated, TaskEventStarted, TaskEventCompleted, TaskEventAbandoned, TaskEventOperatorCompleted,
	TaskEventStopRequested, TaskEventStopped, TaskEventStopFailed, TaskEventRunMilestone,
	TaskEventReviewRequested, TaskEventReviewCompleted, TaskEventReviewFailed, TaskEventVerificationRecorded,
	TaskEventCampaignAllocated, TaskEventSpecificationApproved,
	TaskEventPROpened, TaskEventPRMerged, TaskEventExternalReviewReentered,
	TaskEventTaskLineSet, TaskEventSpecifierTriaged,
}

func (k TaskEventKind) valid() bool {
	switch k {
	case TaskEventCreated, TaskEventStarted, TaskEventCompleted, TaskEventAbandoned, TaskEventOperatorCompleted,
		TaskEventStopRequested, TaskEventStopped, TaskEventStopFailed, TaskEventRunMilestone,
		TaskEventReviewRequested, TaskEventReviewCompleted, TaskEventReviewFailed, TaskEventVerificationRecorded,
		TaskEventCampaignAllocated, TaskEventSpecificationApproved,
		TaskEventPROpened, TaskEventPRMerged, TaskEventExternalReviewReentered,
		TaskEventTaskLineSet, TaskEventSpecifierTriaged:
		return true
	default:
		return false
	}
}

type TaskRunRole string

const (
	TaskRunSpecification  TaskRunRole = "specification"
	TaskRunImplementation TaskRunRole = "implementation"
)

var AllTaskRunRoles = []TaskRunRole{TaskRunSpecification, TaskRunImplementation}

func (r TaskRunRole) valid() bool {
	switch r {
	case TaskRunSpecification, TaskRunImplementation:
		return true
	default:
		return false
	}
}

type TaskEventReview struct {
	InvocationID InvocationID        `json:"invocation_id"`
	Round        int                 `json:"round"`
	HeadSHA      string              `json:"head_sha"`
	BaseSHA      string              `json:"base_sha"`
	Outcome      *ReviewOutcome      `json:"outcome"`
	Failure      *ReviewFailureClass `json:"failure"`
}

type TaskEventVerification struct {
	ItemID  ItemID                `json:"item_id"`
	Class   ReadinessVerdictClass `json:"class"`
	HeadSHA string                `json:"head_sha"`
	BaseSHA string                `json:"base_sha"`
}

type TaskEventExternalReview struct {
	ItemID        ItemID    `json:"item_id"`
	FindingID     FindingID `json:"finding_id"`
	ReviewerLogin string    `json:"reviewer_login"`
	Round         int       `json:"round"`
	HeadSHA       string    `json:"head_sha"`
}

type TaskEventTaskLine struct {
	LineID              Digest              `json:"line_id"`
	Role                RoleName            `json:"role"`
	Agent               *string             `json:"agent"`
	Selection           *TaskLineSelection  `json:"selection"`
	Version             int                 `json:"version"`
	Source              TaskLineSource      `json:"source"`
	SupersededAgent     *string             `json:"superseded_agent"`
	SupersededSelection *TaskLineSelection  `json:"superseded_selection"`
	Provenance          *TaskLineProvenance `json:"provenance"`
}

func (l TaskEventTaskLine) MarshalJSON() ([]byte, error) {
	type plain TaskEventTaskLine
	return json.Marshal(struct {
		plain
		Provenance *TaskLineProvenanceWire `json:"provenance"`
	}{plain(l), l.Provenance.Wire()})
}

func (l TaskEventTaskLine) validate() error {
	superseded := l.SupersededAgent != nil || l.SupersededSelection != nil
	if !contentaddr.Valid(string(l.LineID)) || !l.Role.TaskLineEligible() ||
		l.Version < 1 || (l.Version == 1 && superseded) || !l.Source.valid() ||
		(l.Provenance != nil) != l.Source.CarriesProvenance() {
		return ErrTaskEventDetailMismatch
	}
	if l.Agent == nil && l.Selection == nil {
		if !l.Source.IsLineChange() || l.Version == 1 {
			return ErrTaskEventDetailMismatch
		}
	}
	if !validLineEncoding(l.Agent, l.Selection) || !validLineEncoding(l.SupersededAgent, l.SupersededSelection) {
		return ErrTaskEventDetailMismatch
	}
	if l.Provenance != nil {
		if err := l.Provenance.validate(); err != nil {
			return fmt.Errorf("task event line provenance: %w: %w", ErrTaskEventDetailMismatch, err)
		}
	}
	return nil
}

type TaskEventTriage struct {
	Outcome   TriageOutcome `json:"outcome"`
	Tier      *TriageTier   `json:"tier"`
	Reason    *string       `json:"reason"`
	Escalated bool          `json:"escalated"`
}

func (t TaskEventTriage) validate() error {
	if err := validateTriageOutcome(t.Outcome, t.Tier, t.Reason, t.Escalated); err != nil {
		return fmt.Errorf("task event triage: %w: %w", ErrTaskEventDetailMismatch, err)
	}
	return nil
}

type TaskEvent struct {
	Milestone          *RunMilestone            `json:"milestone"`
	Review             *TaskEventReview         `json:"review"`
	Verification       *TaskEventVerification   `json:"verification"`
	ExternalReview     *TaskEventExternalReview `json:"external_review"`
	Line               *TaskEventTaskLine       `json:"line"`
	Triage             *TaskEventTriage         `json:"triage"`
	Kind               TaskEventKind            `json:"kind"`
	RecordedAt         time.Time                `json:"recorded_at"`
	CampaignID         *CampaignID              `json:"campaign_id"`
	RunID              *RunID                   `json:"run_id"`
	ApprovedSpecDigest *Digest                  `json:"approved_spec_digest"`
	SpecificationRunID *RunID                   `json:"specification_run_id"`
	PRNumber           *int                     `json:"pr_number"`
	PRReference        *PRReference             `json:"pr_reference"`
	MergeCommitSHA     *string                  `json:"merge_commit_sha"`
}

func (e TaskEvent) Validate() error {
	if !e.Kind.valid() {
		return fmt.Errorf("task event kind %q: %w", e.Kind, ErrInvalidTaskEventKind)
	}
	if e.RecordedAt.IsZero() {
		return fmt.Errorf("task event recorded_at: %w", ErrMissingTimestamp)
	}
	if e.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("task event recorded_at: %w", ErrTimestampNotUTC)
	}
	if (e.CampaignID != nil && *e.CampaignID == "") || (e.RunID != nil && *e.RunID == "") ||
		(e.SpecificationRunID != nil && *e.SpecificationRunID == "") {
		return fmt.Errorf("task event identity: %w", ErrEmptyID)
	}
	if (e.ApprovedSpecDigest != nil && *e.ApprovedSpecDigest == "") ||
		(e.MergeCommitSHA != nil && *e.MergeCommitSHA == "") || (e.PRNumber != nil && *e.PRNumber < 1) {
		return fmt.Errorf("task event detail: %w", ErrTaskEventDetailMismatch)
	}
	if (e.PRReference != nil) != (e.PRNumber != nil) {
		return fmt.Errorf("task event pr_reference: %w", ErrTaskEventDetailMismatch)
	}
	if e.PRReference != nil {
		if err := e.PRReference.Validate(); err != nil {
			return fmt.Errorf("task event pr_reference: %w: %w", ErrTaskEventDetailMismatch, err)
		}
		if e.PRReference.Number != *e.PRNumber {
			return fmt.Errorf("task event pr_reference number %d, pr_number %d: %w",
				e.PRReference.Number, *e.PRNumber, ErrTaskEventDetailMismatch)
		}
	}
	check := func(campaign, run, digest, specification, pr, merge bool) error {
		if (e.CampaignID != nil) != campaign || (e.RunID != nil) != run ||
			(e.ApprovedSpecDigest != nil) != digest || (e.SpecificationRunID != nil) != specification ||
			(e.PRNumber != nil) != pr || (e.MergeCommitSHA != nil) != merge {
			return fmt.Errorf("task event %s: %w", e.Kind, ErrTaskEventDetailMismatch)
		}
		return nil
	}
	if (e.Milestone != nil) != (e.Kind == TaskEventRunMilestone) ||
		(e.Review != nil) != (e.Kind == TaskEventReviewRequested || e.Kind == TaskEventReviewCompleted || e.Kind == TaskEventReviewFailed) ||
		(e.Verification != nil) != (e.Kind == TaskEventVerificationRecorded) ||
		(e.ExternalReview != nil) != (e.Kind == TaskEventExternalReviewReentered) ||
		(e.Line != nil) != (e.Kind == TaskEventTaskLineSet) ||
		(e.Triage != nil) != (e.Kind == TaskEventSpecifierTriaged) {
		return ErrTaskEventDetailMismatch
	}
	switch e.Kind {
	case TaskEventStarted, TaskEventCompleted, TaskEventAbandoned, TaskEventOperatorCompleted:
		return check(e.CampaignID != nil, true, false, false, false, false)
	case TaskEventStopRequested, TaskEventStopped, TaskEventStopFailed:
		return check(false, false, false, false, false, false)
	case TaskEventRunMilestone:
		if err := e.Milestone.Validate(); err != nil {
			return err
		}
		if e.RunID == nil || *e.RunID != e.Milestone.RunID || !e.RecordedAt.Equal(e.Milestone.RecordedAt) {
			return ErrTaskEventDetailMismatch
		}
		return check(false, true, false, false, false, false)
	case TaskEventReviewRequested, TaskEventReviewCompleted, TaskEventReviewFailed:
		r := e.Review
		if r.InvocationID == "" || r.Round < 1 || r.HeadSHA == "" || r.BaseSHA == "" ||
			(r.Outcome != nil) != (e.Kind == TaskEventReviewCompleted) || (r.Failure != nil) != (e.Kind == TaskEventReviewFailed) {
			return ErrTaskEventDetailMismatch
		}
		if r.Outcome != nil && !r.Outcome.valid() {
			return ErrTaskEventDetailMismatch
		}
		if r.Failure != nil && !r.Failure.valid() {
			return ErrTaskEventDetailMismatch
		}
		return check(false, true, false, false, false, false)
	case TaskEventVerificationRecorded:
		v := e.Verification
		if v.ItemID == "" || v.HeadSHA == "" || v.BaseSHA == "" || (v.Class != ReadinessReadyClean && v.Class != ReadinessReadyDegraded) {
			return ErrTaskEventDetailMismatch
		}
		return check(false, true, false, false, false, false)
	case TaskEventCreated:
		return check(false, false, false, false, false, false)
	case TaskEventCampaignAllocated:
		return check(true, false, false, true, false, false)
	case TaskEventSpecificationApproved:
		return check(true, true, true, true, false, false)
	case TaskEventPROpened:
		return check(false, true, false, false, true, false)
	case TaskEventPRMerged:
		return check(false, true, false, false, true, true)
	case TaskEventExternalReviewReentered:
		x := e.ExternalReview
		if x.ItemID == "" || x.FindingID == "" || x.Round < 1 || x.HeadSHA == "" ||
			validateExternalReviewerLogin(x.ReviewerLogin) != nil {
			return ErrTaskEventDetailMismatch
		}
		return check(false, true, false, false, true, false)
	case TaskEventTaskLineSet:
		if err := e.Line.validate(); err != nil {
			return err
		}
		return check(false, false, false, false, false, false)
	case TaskEventSpecifierTriaged:
		if err := e.Triage.validate(); err != nil {
			return err
		}
		return check(false, false, false, false, false, false)
	}
	return ErrInvalidTaskEventKind
}

func validLineEncoding(agent *string, selection *TaskLineSelection) bool {
	switch {
	case agent != nil && selection != nil:
		return false
	case agent != nil:
		return validAgentName(*agent)
	case selection != nil:
		return selection.Validate() == nil
	}
	return true
}
