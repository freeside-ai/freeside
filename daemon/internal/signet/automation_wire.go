package signet

import (
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type AutomationStatus struct {
	SyncEpoch    string                 `json:"sync_epoch"`
	AsOfRevision int64                  `json:"as_of_revision"`
	ReadAt       time.Time              `json:"read_at"`
	Roles        []AutomationRoleStatus `json:"roles"`
}

type AutomationRoleStatus struct {
	ProjectID         domain.ProjectID                 `json:"project_id"`
	RepositoryID      *int64                           `json:"repository_id,omitempty"`
	Role              domain.AutomationRole            `json:"role"`
	Holder            *domain.Digest                   `json:"holder,omitempty"`
	Generation        *int64                           `json:"generation,omitempty"`
	ControlRevision   int64                            `json:"control_revision"`
	Enabled           bool                             `json:"enabled"`
	Paused            bool                             `json:"paused"`
	Revoked           bool                             `json:"revoked"`
	Authority         string                           `json:"authority"`
	AvailableControls []domain.AutomationControlAction `json:"available_controls"`
	Grants            []AutomationGrantStatus          `json:"grants"`
	Guidance          AutomationGuidanceStatus         `json:"guidance"`
	Progress          *AutomationProgressStatus        `json:"progress,omitempty"`
	ProgressFreshness string                           `json:"progress_freshness"`
	Activity          string                           `json:"activity"`
	Skips             string                           `json:"skips"`
	Attention         []AutomationAttention            `json:"attention"`
	History           []AutomationHistory              `json:"history"`
}

type AutomationGuidanceStatus struct {
	SourceRepositoryID *int64           `json:"source_repository_id,omitempty"`
	SourceID           *domain.Digest   `json:"source_id,omitempty"`
	SourceRevoked      bool             `json:"source_revoked"`
	Effective          *AutomationPin   `json:"effective,omitempty"`
	Pending            *AutomationSkill `json:"pending,omitempty"`
	PendingStatus      string           `json:"pending_status"`
	Freshness          string           `json:"freshness"`
	SourceHold         string           `json:"source_hold"`
	Rollback           string           `json:"rollback"`
}

type AutomationSkill struct {
	SourceID      domain.Digest `json:"source_id"`
	Commit        string        `json:"commit"`
	Version       *string       `json:"version,omitempty"`
	VersionDigest domain.Digest `json:"version_digest"`
	Digest        domain.Digest `json:"digest"`
}

type AutomationPin struct {
	SnapshotID domain.Digest    `json:"snapshot_id"`
	Generation int64            `json:"generation"`
	Revision   int64            `json:"revision"`
	Build      domain.Digest    `json:"build"`
	Revoked    bool             `json:"revoked"`
	Skill      *AutomationSkill `json:"skill,omitempty"`
}

type AutomationGrantStatus struct {
	GrantID          domain.AutomationGrantID `json:"grant_id"`
	Action           domain.AutomationAction  `json:"action"`
	HostID           *domain.ExecutionHostID  `json:"host_id,omitempty"`
	Revoked          bool                     `json:"revoked"`
	ValidFrom        time.Time                `json:"valid_from"`
	ValidUntil       time.Time                `json:"valid_until"`
	Uses             int64                    `json:"uses"`
	UseLimit         int64                    `json:"use_limit"`
	Cost             int64                    `json:"cost"`
	CostLimit        int64                    `json:"cost_limit"`
	InFlight         int64                    `json:"in_flight"`
	ConcurrencyLimit int64                    `json:"concurrency_limit"`
	AttemptLimit     int                      `json:"attempt_limit"`
}

type AutomationProgressStatus struct {
	Revision    int64           `json:"revision"`
	Cutoff      int64           `json:"cutoff"`
	Through     int64           `json:"through"`
	Gaps        []AutomationGap `json:"gaps"`
	LastEventAt *time.Time      `json:"last_event_at,omitempty"`
}

type AutomationGap struct {
	First int64 `json:"first"`
	Last  int64 `json:"last"`
}

type AutomationAttention struct {
	PR        int                     `json:"pr"`
	Action    domain.AutomationAction `json:"action"`
	HostID    *domain.ExecutionHostID `json:"host_id,omitempty"`
	Evidence  domain.Digest           `json:"evidence"`
	Dismissed bool                    `json:"dismissed"`
	NextStep  string                  `json:"next_step"`
}

type AutomationHistory struct {
	OccurrenceID domain.Digest              `json:"occurrence_id"`
	PR           int                        `json:"pr"`
	Event        domain.AutomationEventKind `json:"event"`
	EventAt      time.Time                  `json:"event_at"`
	Head         string                     `json:"head"`
	MergeCommit  *string                    `json:"merge_commit,omitempty"`
	Evidence     domain.Digest              `json:"evidence"`
	Pin          AutomationPin              `json:"pin"`
	Verification []AutomationVerification   `json:"verification"`
	Advice       []AutomationAdviceStatus   `json:"advice"`
	Effects      []AutomationEffectStatus   `json:"effects"`
}

type AutomationVerification struct {
	Tip          string         `json:"tip"`
	Sequence     int64          `json:"sequence"`
	Head         string         `json:"head"`
	Verification domain.Digest  `json:"verification"`
	Review       domain.Digest  `json:"review"`
	HandBack     *domain.Digest `json:"hand_back,omitempty"`
	Rework       bool           `json:"rework"`
}

type AutomationAdviceStatus struct {
	Facts     domain.Digest `json:"facts"`
	Usage     int64         `json:"usage"`
	WaitUntil *time.Time    `json:"wait_until,omitempty"`
}

type AutomationEffectStatus struct {
	Head          string                    `json:"head"`
	Tip           *string                   `json:"tip,omitempty"`
	NewHead       *string                   `json:"new_head,omitempty"`
	TrackerNumber *int                      `json:"tracker_number,omitempty"`
	ChildPR       *int                      `json:"child_pr,omitempty"`
	CIRunID       *int64                    `json:"ci_run_id,omitempty"`
	CIJobID       *int64                    `json:"ci_job_id,omitempty"`
	Obligation    domain.Digest             `json:"obligation"`
	Action        domain.AutomationAction   `json:"action"`
	HostID        *domain.ExecutionHostID   `json:"host_id,omitempty"`
	State         string                    `json:"state"`
	RetryAt       *time.Time                `json:"retry_at,omitempty"`
	Attempts      []AutomationAttemptStatus `json:"attempts"`
}

type AutomationAttemptStatus struct {
	Head      string                   `json:"head"`
	Tip       *string                  `json:"tip,omitempty"`
	NewHead   *string                  `json:"new_head,omitempty"`
	GrantID   domain.AutomationGrantID `json:"grant_id"`
	AttemptID domain.Digest            `json:"attempt_id"`
	Started   time.Time                `json:"started"`
	Observed  *time.Time               `json:"observed,omitempty"`
	Outcome   string                   `json:"outcome"`
	Evidence  *domain.Digest           `json:"evidence,omitempty"`
}
