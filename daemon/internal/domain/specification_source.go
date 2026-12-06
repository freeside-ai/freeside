package domain

import "fmt"

type IssueSubjectRef struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
	IssueNumber  int    `json:"issue_number"`
}

func (r IssueSubjectRef) Validate() error {
	if r.Repo == "" {
		return fmt.Errorf("issue subject repo: %w", ErrEmptyField)
	}
	if r.RepositoryID <= 0 {
		return fmt.Errorf("issue subject repository_id %d: %w", r.RepositoryID, ErrNonPositive)
	}
	if r.IssueNumber <= 0 {
		return fmt.Errorf("issue subject issue_number %d: %w", r.IssueNumber, ErrNonPositive)
	}
	return nil
}

type SpecificationSource struct {
	Kind               SpecificationSourceKind `json:"kind"`
	WorkItemArtifactID ArtifactID              `json:"work_item_artifact_id,omitempty"`
	IssueSubject       *IssueSubjectRef        `json:"issue_subject"`
}

func (s SpecificationSource) Validate() error {
	if !s.Kind.valid() {
		return fmt.Errorf("specification source kind %q: %w", s.Kind, ErrInvalidSpecificationSourceKind)
	}
	switch s.Kind {
	case SpecificationSourceWorkItemArtifact:
		if s.WorkItemArtifactID == "" {
			return fmt.Errorf("specification source work_item_artifact_id: %w", ErrEmptyID)
		}
		if s.IssueSubject != nil {
			return fmt.Errorf("work_item_artifact source carries an issue subject: %w", ErrSpecificationSourceInconsistent)
		}
		return nil
	case SpecificationSourceIssueSubject:
		if s.WorkItemArtifactID != "" {
			return fmt.Errorf("issue_subject source carries a spec artifact: %w", ErrSpecificationSourceInconsistent)
		}
		if s.IssueSubject == nil {
			return fmt.Errorf("issue_subject source has no issue subject: %w", ErrSpecificationSourceInconsistent)
		}
		return s.IssueSubject.Validate()
	}
	return ErrSpecificationSourceInconsistent
}
