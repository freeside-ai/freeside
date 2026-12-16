package domain

import (
	"fmt"
	"time"
)

type Task struct {
	ID             TaskID               `json:"id"`
	ProjectID      ProjectID            `json:"project_id"`
	Source         *SpecificationSource `json:"source"`
	SubmittedIssue *IssueSubjectRef     `json:"submitted_issue"`
	Name           DisplayName          `json:"name"`
	CreatedAt      time.Time            `json:"created_at"`
	CampaignIDs    []CampaignID         `json:"campaign_ids"`
	LifecycleFacts []TaskLifecycleFact  `json:"lifecycle_facts"`
	Cancellation   *TaskCancellation    `json:"cancellation"`
}

type TaskLifecycleFact struct {
	EpisodeOrdinal int                   `json:"-"`
	Ordinal        int                   `json:"ordinal"`
	Kind           TaskLifecycleFactKind `json:"kind"`
	RunID          RunID                 `json:"run_id"`
	CampaignID     *CampaignID           `json:"campaign_id"`
	BindingUnitID  *WorkUnitID           `json:"binding_unit_id"`
	SourceID       string                `json:"source_id"`
	RecordedAt     time.Time             `json:"recorded_at"`
}

func (f TaskLifecycleFact) Validate() error {
	if !f.Kind.valid() {
		return fmt.Errorf("task lifecycle fact kind %q: %w", f.Kind, ErrInvalidTaskLifecycleFact)
	}
	if f.Ordinal < 1 {
		return fmt.Errorf("task lifecycle fact ordinal %d: %w", f.Ordinal, ErrNonContiguous)
	}
	if f.RunID == "" {
		return fmt.Errorf("task lifecycle fact run_id: %w", ErrEmptyID)
	}
	if f.SourceID == "" {
		return fmt.Errorf("task lifecycle fact source_id: %w", ErrEmptyField)
	}
	if f.CampaignID != nil && *f.CampaignID == "" {
		return fmt.Errorf("task lifecycle fact campaign_id: %w", ErrEmptyField)
	}
	switch f.Kind {
	case TaskLifecycleCompleted:
		if f.BindingUnitID == nil || *f.BindingUnitID == "" {
			return fmt.Errorf("task lifecycle completed fact binding_unit_id: %w", ErrEmptyField)
		}
	case TaskLifecycleStarted, TaskLifecycleAbandoned, TaskLifecycleOperatorCompleted:
		if f.BindingUnitID != nil {
			return fmt.Errorf("task lifecycle %s fact binding_unit_id: %w", f.Kind, ErrInvalidTaskLifecycleFact)
		}
	}
	if f.RecordedAt.IsZero() {
		return fmt.Errorf("task lifecycle fact recorded_at: %w", ErrMissingTimestamp)
	}
	if f.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("task lifecycle fact recorded_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

func AbandonSourceID(start TaskLifecycleFact) string {
	return "abandon:" + start.SourceID
}

func TaskWIP(t Task) bool {
	newestStart := -1
	for i, f := range t.LifecycleFacts {
		if f.Kind == TaskLifecycleStarted {
			newestStart = i
		}
	}
	if newestStart < 0 {
		return false
	}
	if t.confirmedCancellationForCurrentEpisode() {
		return false
	}
	start := t.LifecycleFacts[newestStart]
	c := t.Cancellation
	awaitingTeardown := c != nil && c.ClosedPRMerged != nil && c.Target.EpisodeOrdinal == start.Ordinal
	for i := newestStart + 1; i < len(t.LifecycleFacts); i++ {
		f := t.LifecycleFacts[i]
		switch f.Kind {
		case TaskLifecycleAbandoned:
			if !awaitingTeardown || f.RunID == start.RunID && f.SourceID == AbandonSourceID(start) {
				return false
			}
		case TaskLifecycleCompleted, TaskLifecycleOperatorCompleted:
			if !awaitingTeardown && completesEpisode(f, start) {
				return false
			}
		case TaskLifecycleStarted:
		}
	}
	return true
}

func completesEpisode(fact, start TaskLifecycleFact) bool {
	return (fact.Kind == TaskLifecycleCompleted || fact.Kind == TaskLifecycleOperatorCompleted) &&
		fact.Ordinal > start.Ordinal && sameCampaign(fact.CampaignID, start.CampaignID) &&
		(fact.EpisodeOrdinal == 0 || fact.EpisodeOrdinal == start.Ordinal)
}

func (t Task) DisplayLifecycle(newest *RunLifecycle) *TaskLifecycle {
	var value TaskLifecycle
	start := t.CurrentStart()
	if start != nil {
		for _, fact := range t.LifecycleFacts {
			if completesEpisode(fact, *start) {
				value = TaskFinished
				return &value
			}
		}
	}
	if t.confirmedCancellationForCurrentEpisode() {
		value = TaskStopped
		if t.Cancellation.ClosedPRMerged != nil {
			value = TaskFinished
		}
		return &value
	}
	if start != nil {
		for _, fact := range t.LifecycleFacts {
			if fact.Ordinal > start.Ordinal && fact.Kind == TaskLifecycleAbandoned {
				value = TaskAbandoned
				return &value
			}
		}
	}
	if newest == nil {
		return nil
	}
	switch *newest {
	case RunLifecycleActive:
		value = TaskActive
	case RunLifecycleFinished:
		value = TaskFinished
	}
	return &value
}

func (t Task) HasConfirmedRunStop() bool {
	if t.Cancellation != nil && t.Cancellation.ClosedPRMerged != nil {
		return t.confirmedCancellationForCurrentEpisode()
	}
	lifecycle := t.DisplayLifecycle(nil)
	return lifecycle != nil && *lifecycle == TaskStopped
}

func (t Task) confirmedCancellationForCurrentEpisode() bool {
	if t.Cancellation == nil || t.Cancellation.State != TaskCancellationConfirmed {
		return false
	}
	ordinal := 0
	if start := t.CurrentStart(); start != nil {
		ordinal = start.Ordinal
	}
	return t.Cancellation.Target.EpisodeOrdinal == ordinal
}

func sameCampaign(a, b *CampaignID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (t Task) CurrentStart() *TaskLifecycleFact {
	var start *TaskLifecycleFact
	for i := range t.LifecycleFacts {
		if t.LifecycleFacts[i].Kind == TaskLifecycleStarted {
			f := t.LifecycleFacts[i]
			start = &f
		}
	}
	return start
}

func (t Task) Issue() *IssueSubjectRef {
	if t.Source != nil && t.Source.IssueSubject != nil {
		return t.Source.IssueSubject
	}
	return t.SubmittedIssue
}

func (t Task) Validate() error {
	if t.ID == "" || t.ProjectID == "" {
		return fmt.Errorf("task identity: %w", ErrEmptyID)
	}
	if t.CreatedAt.IsZero() || t.CampaignIDs == nil {
		return fmt.Errorf("task creation and campaigns: %w", ErrEmptyField)
	}
	if t.Source != nil {
		if err := t.Source.Validate(); err != nil {
			return err
		}
	}
	if t.SubmittedIssue != nil {
		if t.Source == nil || t.Source.Kind != SpecificationSourceWorkItemArtifact {
			return fmt.Errorf("task submitted issue without a submitted source: %w", ErrSpecificationSourceInconsistent)
		}
		if err := t.SubmittedIssue.Validate(); err != nil {
			return err
		}
	}
	if err := t.Name.Validate(); err != nil {
		return err
	}
	if t.Name.Source == DisplayNameSourceName {
		return fmt.Errorf("task name source: %w", ErrCardFactInconsistent)
	}
	seen := make(map[CampaignID]bool, len(t.CampaignIDs))
	for _, id := range t.CampaignIDs {
		if id == "" || seen[id] {
			return fmt.Errorf("task campaign %q: %w", id, ErrDuplicate)
		}
		seen[id] = true
	}
	seenSource := make(map[string]bool, len(t.LifecycleFacts))
	for idx, f := range t.LifecycleFacts {
		if err := f.Validate(); err != nil {
			return err
		}
		if want := idx + 1; f.Ordinal != want {
			return fmt.Errorf("task lifecycle fact ordinal %d, want %d: %w", f.Ordinal, want, ErrNonContiguous)
		}
		if seenSource[f.SourceID] {
			return fmt.Errorf("task lifecycle fact source %q: %w", f.SourceID, ErrDuplicate)
		}
		seenSource[f.SourceID] = true
	}
	return nil
}
