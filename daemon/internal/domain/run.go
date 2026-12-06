package domain

import "fmt"

type Run struct {
	ID            RunID         `json:"id"`
	TaskID        TaskID        `json:"task_id,omitempty"`
	ProjectID     ProjectID     `json:"project_id"`
	SpecDigest    Digest        `json:"spec_digest"`
	PolicyDigest  Digest        `json:"policy_digest"`
	CampaignID    CampaignID    `json:"campaign_id,omitempty"`
	AttemptNumber int           `json:"attempt_number,omitempty"`
	AttemptReason string        `json:"attempt_reason,omitempty"`
	ParentRunID   RunID         `json:"parent_run_id,omitempty"`
	Base          *BaseRevision `json:"base"`
	Stages        []Stage       `json:"stages"`
}

func (r Run) Validate() error {
	if r.ID == "" {
		return fmt.Errorf("run id: %w", ErrEmptyID)
	}
	if r.ProjectID == "" {
		return fmt.Errorf("run %s project_id: %w", r.ID, ErrEmptyID)
	}
	if r.SpecDigest == "" {
		return fmt.Errorf("run %s spec_digest: %w", r.ID, ErrEmptyField)
	}
	if r.PolicyDigest == "" {
		return fmt.Errorf("run %s policy_digest: %w", r.ID, ErrEmptyField)
	}
	if err := validateProductionLineage(r.CampaignID, r.AttemptNumber, r.AttemptReason, r.ParentRunID); err != nil {
		return fmt.Errorf("run %s: %w", r.ID, err)
	}
	if r.Base != nil {
		if err := r.Base.Validate(); err != nil {
			return fmt.Errorf("run %s base: %w", r.ID, err)
		}
	}
	seenStages := make(map[StageID]struct{}, len(r.Stages))
	seenInvocation := make(map[InvocationID]struct{})
	for _, s := range r.Stages {
		if err := s.Validate(); err != nil {
			return err
		}
		if s.RunID != r.ID {
			return fmt.Errorf("stage %s run_id %q under run %s: %w", s.ID, s.RunID, r.ID, ErrParentKeyMismatch)
		}
		if _, dup := seenStages[s.ID]; dup {
			return fmt.Errorf("stage %s: %w", s.ID, ErrDuplicate)
		}
		seenStages[s.ID] = struct{}{}
		for _, a := range s.Attempts {
			if _, dup := seenInvocation[a.InvocationID]; dup {
				return fmt.Errorf("attempt %s invocation_id %s reused across run %s: %w", a.ID, a.InvocationID, r.ID, ErrDuplicate)
			}
			seenInvocation[a.InvocationID] = struct{}{}
		}
	}
	return nil
}

type Stage struct {
	ID       StageID   `json:"id"`
	RunID    RunID     `json:"run_id"`
	Name     string    `json:"name"`
	Attempts []Attempt `json:"attempts"`
}

func (s Stage) Validate() error {
	if s.ID == "" {
		return fmt.Errorf("stage id: %w", ErrEmptyID)
	}
	if s.RunID == "" {
		return fmt.Errorf("stage %s run_id: %w", s.ID, ErrEmptyID)
	}
	if s.Name == "" {
		return fmt.Errorf("stage %s name: %w", s.ID, ErrEmptyField)
	}
	seenID := make(map[AttemptID]struct{}, len(s.Attempts))
	seenInvocation := make(map[InvocationID]struct{}, len(s.Attempts))
	for idx, a := range s.Attempts {
		if err := a.Validate(); err != nil {
			return err
		}
		if a.StageID != s.ID {
			return fmt.Errorf("attempt %s stage_id %q under stage %s: %w", a.ID, a.StageID, s.ID, ErrParentKeyMismatch)
		}
		if _, dup := seenID[a.ID]; dup {
			return fmt.Errorf("attempt id %s: %w", a.ID, ErrDuplicate)
		}
		if want := idx + 1; a.Number != want {
			return fmt.Errorf("attempt %s number %d, want %d: %w", a.ID, a.Number, want, ErrNonContiguous)
		}
		if _, dup := seenInvocation[a.InvocationID]; dup {
			return fmt.Errorf("attempt %s invocation_id %s: %w", a.ID, a.InvocationID, ErrDuplicate)
		}
		seenID[a.ID] = struct{}{}
		seenInvocation[a.InvocationID] = struct{}{}
	}
	return nil
}

type Attempt struct {
	ID           AttemptID       `json:"id"`
	StageID      StageID         `json:"stage_id"`
	Number       int             `json:"number"`
	InvocationID InvocationID    `json:"invocation_id"`
	Purpose      *AttemptPurpose `json:"purpose"`
}

func (a Attempt) Validate() error {
	if a.ID == "" {
		return fmt.Errorf("attempt id: %w", ErrEmptyID)
	}
	if a.StageID == "" {
		return fmt.Errorf("attempt %s stage_id: %w", a.ID, ErrEmptyID)
	}
	if a.InvocationID == "" {
		return fmt.Errorf("attempt %s invocation_id: %w", a.ID, ErrEmptyID)
	}
	if a.Number < 1 {
		return fmt.Errorf("attempt %s number %d: %w", a.ID, a.Number, ErrNonPositive)
	}
	if a.Purpose != nil && !a.Purpose.valid() {
		return fmt.Errorf("attempt %s purpose %q: %w", a.ID, *a.Purpose, ErrInvalidAttemptPurpose)
	}
	return nil
}

func sameAttempt(a, b Attempt) bool {
	aPurpose, bPurpose := a.Purpose, b.Purpose
	a.Purpose, b.Purpose = nil, nil
	if a != b {
		return false
	}
	if aPurpose == nil || bPurpose == nil {
		return aPurpose == bPurpose
	}
	return *aPurpose == *bPurpose
}
