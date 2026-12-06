package domain

import (
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
)

type ProjectReadinessCheck string

const (
	ProjectReadinessTrustProfile         ProjectReadinessCheck = "trust_profile"
	ProjectReadinessReviewConfiguration  ProjectReadinessCheck = "review_configuration"
	ProjectReadinessRepositoryBase       ProjectReadinessCheck = "repository_base"
	ProjectReadinessPublicationAuthority ProjectReadinessCheck = "publication_authority"
	ProjectReadinessWriterImage          ProjectReadinessCheck = "writer_image"
)

var AllProjectReadinessChecks = []ProjectReadinessCheck{
	ProjectReadinessTrustProfile, ProjectReadinessReviewConfiguration, ProjectReadinessRepositoryBase,
	ProjectReadinessPublicationAuthority, ProjectReadinessWriterImage,
}

func (c ProjectReadinessCheck) valid() bool {
	switch c {
	case ProjectReadinessTrustProfile, ProjectReadinessReviewConfiguration, ProjectReadinessRepositoryBase,
		ProjectReadinessPublicationAuthority, ProjectReadinessWriterImage:
		return true
	default:
		return false
	}
}

func (c ProjectReadinessCheck) StoreLocal() bool {
	switch c {
	case ProjectReadinessTrustProfile, ProjectReadinessReviewConfiguration:
		return true
	case ProjectReadinessRepositoryBase, ProjectReadinessPublicationAuthority, ProjectReadinessWriterImage:
		return false
	}
	return false
}

type ProjectReadinessStatus string

const (
	ProjectReadinessPassed      ProjectReadinessStatus = "passed"
	ProjectReadinessFailed      ProjectReadinessStatus = "failed"
	ProjectReadinessUnavailable ProjectReadinessStatus = "unavailable"
)

var AllProjectReadinessStatuses = []ProjectReadinessStatus{
	ProjectReadinessPassed, ProjectReadinessFailed, ProjectReadinessUnavailable,
}

func (s ProjectReadinessStatus) valid() bool {
	switch s {
	case ProjectReadinessPassed, ProjectReadinessFailed, ProjectReadinessUnavailable:
		return true
	default:
		return false
	}
}

const maxProjectReadinessDetail = 1024

type ProjectReadinessResult struct {
	Check     ProjectReadinessCheck  `json:"check"`
	Status    ProjectReadinessStatus `json:"status"`
	Detail    string                 `json:"detail"`
	CheckedAt time.Time              `json:"checked_at"`
}

type ProjectReadiness struct {
	ProjectID   ProjectID                `json:"project_id"`
	Settings    *SettingsRevisions       `json:"settings"`
	Results     []ProjectReadinessResult `json:"results"`
	EvaluatedAt time.Time                `json:"evaluated_at"`
}

func (r ProjectReadiness) Validate() error {
	if r.ProjectID == "" {
		return fmt.Errorf("project readiness project_id: %w", ErrEmptyID)
	}
	if r.Settings != nil {
		if err := r.Settings.Validate(); err != nil {
			return fmt.Errorf("project %q readiness: %w", r.ProjectID, err)
		}
	}
	if err := validateUTC("project readiness evaluated_at", r.EvaluatedAt); err != nil {
		return fmt.Errorf("project %q: %w", r.ProjectID, err)
	}
	if len(r.Results) != len(AllProjectReadinessChecks) {
		return fmt.Errorf("project %q readiness holds %d results, want %d: %w",
			r.ProjectID, len(r.Results), len(AllProjectReadinessChecks), ErrProjectReadinessInconsistent)
	}
	for i, result := range r.Results {
		if result.Check != AllProjectReadinessChecks[i] {
			return fmt.Errorf("project %q readiness result %d is %q, want %q: %w",
				r.ProjectID, i, result.Check, AllProjectReadinessChecks[i], ErrProjectReadinessInconsistent)
		}
		if err := result.validate(); err != nil {
			return fmt.Errorf("project %q readiness %s: %w", r.ProjectID, result.Check, err)
		}
	}
	return nil
}

func (r ProjectReadinessResult) validate() error {
	if !r.Status.valid() {
		return fmt.Errorf("status %q: %w", r.Status, ErrProjectReadinessInconsistent)
	}
	if (r.Status == ProjectReadinessPassed) != (r.Detail == "") {
		return fmt.Errorf("status %q with detail %q: %w", r.Status, r.Detail, ErrProjectReadinessInconsistent)
	}
	if len(r.Detail) > maxProjectReadinessDetail {
		return fmt.Errorf("detail of %d bytes: %w", len(r.Detail), ErrProjectReadinessInconsistent)
	}
	for _, rule := range credentialpattern.All() {
		if rule.Pattern.MatchString(r.Detail) {
			return fmt.Errorf("detail carries %s: %w", rule.Name, ErrProjectReadinessInconsistent)
		}
	}
	return validateUTC("checked_at", r.CheckedAt)
}

func validateUTC(field string, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("%s: %w", field, ErrMissingTimestamp)
	}
	if at.Location() != time.UTC {
		return fmt.Errorf("%s: %w", field, ErrTimestampNotUTC)
	}
	return nil
}

func (r ProjectReadiness) Ready() bool {
	return len(r.NotPassed()) == 0
}

func (r ProjectReadiness) NotPassed() []ProjectReadinessResult {
	var out []ProjectReadinessResult
	for _, result := range r.Results {
		if result.Status != ProjectReadinessPassed {
			out = append(out, result)
		}
	}
	return out
}

func (r ProjectReadiness) Result(check ProjectReadinessCheck) (ProjectReadinessResult, bool) {
	for _, result := range r.Results {
		if result.Check == check {
			return result, true
		}
	}
	return ProjectReadinessResult{}, false
}

func SameSettings(a, b *SettingsRevisions) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

type ProjectNotReadyError struct {
	ProjectID ProjectID
	Reason    string
	NotPassed []ProjectReadinessResult
}

func (e *ProjectNotReadyError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("project %s is not ready for new work: %s", e.ProjectID, e.Reason)
	}
	parts := make([]string, 0, len(e.NotPassed))
	for _, result := range e.NotPassed {
		parts = append(parts, fmt.Sprintf("%s %s (%s)", result.Check, result.Status, result.Detail))
	}
	return fmt.Sprintf("project %s is not ready for new work: %s", e.ProjectID, strings.Join(parts, "; "))
}

func (e *ProjectNotReadyError) Unwrap() error { return ErrProjectNotReady }

func (e *ProjectNotReadyError) OnlyNotPassed(check ProjectReadinessCheck) bool {
	return e.Reason == "" && len(e.NotPassed) == 1 && e.NotPassed[0].Check == check
}
