package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type IntakeSubjectBinding struct {
	ProjectID            ProjectID           `json:"project_id"`
	WorkUnitID           WorkUnitID          `json:"work_unit_id"`
	SpecificationRunID   RunID               `json:"specification_run_id"`
	PolicyArtifactID     ArtifactID          `json:"policy_artifact_id"`
	PolicyArtifactDigest Digest              `json:"policy_artifact_digest"`
	ResolvedPolicyDigest Digest              `json:"resolved_policy_digest"`
	Source               SpecificationSource `json:"source"`
}

func (b IntakeSubjectBinding) Validate() error {
	if b.ProjectID == "" {
		return fmt.Errorf("intake subject project_id: %w", ErrEmptyID)
	}
	if b.WorkUnitID == "" {
		return fmt.Errorf("intake subject work_unit_id: %w", ErrEmptyID)
	}
	if b.SpecificationRunID == "" {
		return fmt.Errorf("intake subject specification_run_id: %w", ErrEmptyID)
	}
	if b.WorkUnitID != WorkUnitIDForRun(b.SpecificationRunID) {
		return fmt.Errorf("intake subject work_unit_id %q is not derived from run %q: %w",
			b.WorkUnitID, b.SpecificationRunID, ErrIntakeOccurrenceInconsistent)
	}
	if b.PolicyArtifactID == "" {
		return fmt.Errorf("intake subject policy_artifact_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(b.PolicyArtifactDigest)) {
		return fmt.Errorf("intake subject policy_artifact_digest %q: %w",
			b.PolicyArtifactDigest, ErrIntakeOccurrenceInconsistent)
	}
	if !contentaddr.Valid(string(b.ResolvedPolicyDigest)) {
		return fmt.Errorf("intake subject resolved_policy_digest %q: %w",
			b.ResolvedPolicyDigest, ErrIntakeOccurrenceInconsistent)
	}
	if b.PolicyArtifactDigest != b.ResolvedPolicyDigest {
		return fmt.Errorf("intake subject policy_artifact_digest %q differs from resolved_policy_digest %q: %w",
			b.PolicyArtifactDigest, b.ResolvedPolicyDigest, ErrIntakeOccurrenceInconsistent)
	}
	return b.Source.Validate()
}

type IntakeAdmission struct {
	AdmissionKey       ProposalAdmissionKey `json:"admission_key"`
	ProposalInstanceID ProposalInstanceID   `json:"proposal_instance_id"`
	ProposalDigest     Digest               `json:"proposal_digest"`
	Subject            IntakeSubjectBinding `json:"subject"`
}

func (a IntakeAdmission) Validate() error {
	if err := a.AdmissionKey.Validate(); err != nil {
		return fmt.Errorf("intake admission key: %w", err)
	}
	if a.AdmissionKey.Source != ProposalSourceUpstreamEvent {
		return fmt.Errorf("intake admission key source %q: %w",
			a.AdmissionKey.Source, ErrIntakeOccurrenceInconsistent)
	}
	if a.ProposalInstanceID == "" {
		return fmt.Errorf("intake admission proposal_instance_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(a.ProposalDigest)) {
		return fmt.Errorf("intake admission proposal_digest %q: %w",
			a.ProposalDigest, ErrIntakeOccurrenceInconsistent)
	}
	return a.Subject.Validate()
}

type IntakeStartRefusal struct {
	Reason     IntakeStartRefusalReason `json:"reason"`
	RecordedAt time.Time                `json:"recorded_at"`
}

func (r IntakeStartRefusal) Validate() error {
	if !r.Reason.valid() {
		return fmt.Errorf("intake start refusal reason %q: %w", r.Reason, ErrInvalidIntakeStartRefusalReason)
	}
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("intake start refusal recorded_at: %w", ErrMissingTimestamp)
	}
	if r.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("intake start refusal recorded_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type IntakeSupersession struct {
	Reason     IntakeSupersessionReason `json:"reason"`
	RecordedAt time.Time                `json:"recorded_at"`
}

func (s IntakeSupersession) Validate() error {
	if !s.Reason.valid() {
		return fmt.Errorf("intake supersession reason %q: %w", s.Reason, ErrInvalidIntakeSupersessionReason)
	}
	if s.RecordedAt.IsZero() {
		return fmt.Errorf("intake supersession recorded_at: %w", ErrMissingTimestamp)
	}
	if s.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("intake supersession recorded_at: %w", ErrTimestampNotUTC)
	}
	return nil
}

type IntakeOccurrence struct {
	Repo         string                `json:"repo"`
	RepositoryID int64                 `json:"repository_id"`
	IssueNumber  int                   `json:"issue_number"`
	Label        string                `json:"label"`
	Ordinal      int                   `json:"ordinal"`
	State        IntakeOccurrenceState `json:"state"`
	Admission    *IntakeAdmission      `json:"admission"`
	Refusal      *IntakeStartRefusal   `json:"refusal"`
	Supersession *IntakeSupersession   `json:"supersession"`
	RecordedAt   time.Time             `json:"recorded_at"`
}

func intakeOccurrenceSuccessors(s IntakeOccurrenceState) []IntakeOccurrenceState {
	switch s {
	case IntakeOccurrencePresent:
		return []IntakeOccurrenceState{
			IntakeOccurrencePresent, IntakeOccurrenceAbsent, IntakeOccurrenceClosed, IntakeOccurrenceReleased,
		}
	case IntakeOccurrenceAbsent:
		return []IntakeOccurrenceState{IntakeOccurrenceAbsent, IntakeOccurrenceClosed}
	case IntakeOccurrenceClosed:
		return []IntakeOccurrenceState{IntakeOccurrenceClosed}
	case IntakeOccurrenceReleased:
		return []IntakeOccurrenceState{IntakeOccurrenceReleased}
	}
	return nil
}

func (s IntakeOccurrenceState) CanTransitionTo(next IntakeOccurrenceState) bool {
	return slices.Contains(intakeOccurrenceSuccessors(s), next)
}

func (o IntakeOccurrence) UpstreamEventID() string {
	return fmt.Sprintf("label-intake/%d/%d/%s/%d", o.RepositoryID, o.IssueNumber, o.Label, o.Ordinal)
}

func (o IntakeOccurrence) ProposalAdmissionKey() ProposalAdmissionKey {
	return ProposalAdmissionKey{Source: ProposalSourceUpstreamEvent, UpstreamEventID: o.UpstreamEventID()}
}

func (o IntakeOccurrence) Validate() error {
	if o.Repo == "" {
		return fmt.Errorf("intake occurrence repo: %w", ErrEmptyField)
	}
	if o.RepositoryID <= 0 {
		return fmt.Errorf("intake occurrence repository_id %d: %w", o.RepositoryID, ErrNonPositive)
	}
	if o.IssueNumber <= 0 {
		return fmt.Errorf("intake occurrence issue_number %d: %w", o.IssueNumber, ErrNonPositive)
	}
	if o.Label == "" {
		return fmt.Errorf("intake occurrence label: %w", ErrEmptyField)
	}
	if o.Ordinal < 1 {
		return fmt.Errorf("intake occurrence ordinal %d: %w", o.Ordinal, ErrNonPositive)
	}
	if !o.State.valid() {
		return fmt.Errorf("intake occurrence state %q: %w", o.State, ErrInvalidIntakeOccurrenceState)
	}
	if !validProposalOccurrenceID(o.UpstreamEventID()) {
		return fmt.Errorf("intake occurrence derives an invalid upstream-event id: %w", ErrIntakeOccurrenceInconsistent)
	}
	if o.RecordedAt.IsZero() {
		return fmt.Errorf("intake occurrence recorded_at: %w", ErrMissingTimestamp)
	}
	if o.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("intake occurrence recorded_at: %w", ErrTimestampNotUTC)
	}
	if o.Admission != nil {
		if err := o.Admission.Validate(); err != nil {
			return err
		}
		want, err := o.ProposalAdmissionKey().String()
		if err != nil {
			return err
		}
		got, err := o.Admission.AdmissionKey.String()
		if err != nil {
			return err
		}
		if want != got {
			return fmt.Errorf("intake admission key does not derive from the occurrence: %w", ErrIntakeOccurrenceInconsistent)
		}
		if err := o.validateAdmissionSubjectIssue(); err != nil {
			return err
		}
	}
	if o.Refusal != nil {
		if o.Admission == nil {
			return fmt.Errorf("intake refusal without an admitted proposal: %w", ErrIntakeOccurrenceInconsistent)
		}
		if err := o.Refusal.Validate(); err != nil {
			return err
		}
	}
	if o.Supersession != nil {
		if o.Admission == nil {
			return fmt.Errorf("intake supersession without an admitted proposal: %w", ErrIntakeOccurrenceInconsistent)
		}
		if o.State == IntakeOccurrencePresent {
			return fmt.Errorf("intake supersession while the label is present: %w", ErrIntakeOccurrenceInconsistent)
		}
		if err := o.Supersession.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (o IntakeOccurrence) validateAdmissionSubjectIssue() error {
	source := o.Admission.Subject.Source
	if source.Kind != SpecificationSourceIssueSubject {
		return fmt.Errorf("intake admission subject must name the occurrence's issue, not a %q source: %w",
			source.Kind, ErrIntakeOccurrenceInconsistent)
	}
	ref := source.IssueSubject
	if ref.Repo != o.Repo || ref.RepositoryID != o.RepositoryID || ref.IssueNumber != o.IssueNumber {
		return fmt.Errorf("intake subject issue reference does not name the occurrence's issue: %w",
			ErrIntakeOccurrenceInconsistent)
	}
	return nil
}

func NewIntakeOccurrence(
	repo string, repositoryID int64, issueNumber int, label string, ordinal int, recordedAt time.Time,
) (IntakeOccurrence, error) {
	o := IntakeOccurrence{
		Repo: repo, RepositoryID: repositoryID, IssueNumber: issueNumber,
		Label: label, Ordinal: ordinal, State: IntakeOccurrencePresent,
		RecordedAt: recordedAt.UTC(),
	}
	if err := o.Validate(); err != nil {
		return IntakeOccurrence{}, err
	}
	return o, nil
}

func IntakeImplementationRunID(occurrence IntakeOccurrence) RunID {
	sum := sha256.Sum256([]byte("freeside.label-intake.implementation/v1\x00" + occurrence.UpstreamEventID()))
	return RunID("run-" + hex.EncodeToString(sum[:]))
}
