package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var intakeTS = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func admittedOccurrence(t *testing.T) domain.IntakeOccurrence {
	t.Helper()
	o := domain.IntakeOccurrence{
		Repo: "owner/repo", RepositoryID: 42, IssueNumber: 7, Label: "freeside",
		Ordinal: 2, State: domain.IntakeOccurrenceAbsent,
		Admission: &domain.IntakeAdmission{
			ProposalInstanceID: "proposal-1",
			ProposalDigest:     domain.Digest(contentaddr.Sum([]byte("p"))),
			Subject: domain.IntakeSubjectBinding{
				ProjectID: "proj-1", SpecificationRunID: "run-spec-1",
				WorkUnitID:           domain.WorkUnitIDForRun("run-spec-1"),
				PolicyArtifactID:     "policy-art-1",
				PolicyArtifactDigest: domain.Digest(contentaddr.Sum([]byte("rp"))),
				ResolvedPolicyDigest: domain.Digest(contentaddr.Sum([]byte("rp"))),
				Source: domain.SpecificationSource{
					Kind:         domain.SpecificationSourceIssueSubject,
					IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 42, IssueNumber: 7},
				},
			},
		},
		RecordedAt: intakeTS,
	}
	o.Admission.AdmissionKey = o.ProposalAdmissionKey()
	if err := o.Validate(); err != nil {
		t.Fatalf("baseline admitted occurrence is not valid: %v", err)
	}
	return o
}

func TestIntakeOccurrenceValidateRejects(t *testing.T) {
	cases := []struct {
		name string
		want error
		mut  func(o *domain.IntakeOccurrence)
	}{
		{"invalid state", domain.ErrInvalidIntakeOccurrenceState, func(o *domain.IntakeOccurrence) { o.State = "gone" }},
		{"tampered admission key", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			foreign := *o
			foreign.Ordinal = 99
			o.Admission.AdmissionKey = foreign.ProposalAdmissionKey()
		}},
		{"foreign issue subject", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission.Subject.Source.IssueSubject.IssueNumber = 8
		}},
		{"stale policy digest", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission.Subject.PolicyArtifactDigest = "sha256:not-canonical"
		}},
		{"work unit not derived", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission.Subject.WorkUnitID = "workunit-foreign"
		}},
		{"policy artifact digest differs from resolved", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission.Subject.PolicyArtifactDigest = domain.Digest(contentaddr.Sum([]byte("other")))
		}},
		{"supersession without admission", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission = nil
			o.Supersession = &domain.IntakeSupersession{Reason: domain.IntakeSupersededIssueClosed, RecordedAt: intakeTS}
		}},
		{"supersession while present", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.State = domain.IntakeOccurrencePresent
			o.Supersession = &domain.IntakeSupersession{Reason: domain.IntakeSupersededLabelRemoved, RecordedAt: intakeTS}
		}},
		{"bad refusal reason", domain.ErrInvalidIntakeStartRefusalReason, func(o *domain.IntakeOccurrence) {
			o.Refusal = &domain.IntakeStartRefusal{Reason: "nope", RecordedAt: intakeTS}
		}},
		{"admission subject not issue_subject", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission.Subject.Source = domain.SpecificationSource{
				Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: "spec-art-1",
			}
		}},
		{"refusal without admission", domain.ErrIntakeOccurrenceInconsistent, func(o *domain.IntakeOccurrence) {
			o.Admission = nil
			o.Refusal = &domain.IntakeStartRefusal{Reason: domain.IntakeRefusalWIPCapExhausted, RecordedAt: intakeTS}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := admittedOccurrence(t)
			tc.mut(&o)
			err := o.Validate()
			if !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestIntakeSupersessionValidate(t *testing.T) {
	o := admittedOccurrence(t)
	o.Supersession = &domain.IntakeSupersession{Reason: domain.IntakeSupersededLabelRemoved, RecordedAt: intakeTS}
	if err := o.Validate(); err != nil {
		t.Fatalf("valid superseded occurrence: %v", err)
	}
	o.Supersession = &domain.IntakeSupersession{Reason: "nope", RecordedAt: intakeTS}
	if err := o.Validate(); !errors.Is(err, domain.ErrInvalidIntakeSupersessionReason) {
		t.Fatalf("Validate() = %v, want %v", err, domain.ErrInvalidIntakeSupersessionReason)
	}
}

func TestIntakeOccurrenceKeyDerivation(t *testing.T) {
	o := admittedOccurrence(t)
	first, err := o.ProposalAdmissionKey().String()
	if err != nil {
		t.Fatal(err)
	}
	again, err := o.ProposalAdmissionKey().String()
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatalf("same occurrence derived %q then %q", first, again)
	}
	next := o
	next.Ordinal = 3
	other, err := next.ProposalAdmissionKey().String()
	if err != nil {
		t.Fatal(err)
	}
	if other == first {
		t.Fatalf("ordinal 2 and 3 collide on %q", first)
	}
	if want := "label-intake/42/7/freeside/2"; o.UpstreamEventID() != want {
		t.Fatalf("UpstreamEventID() = %q, want %q", o.UpstreamEventID(), want)
	}
}

func TestIntakeOccurrenceTransitions(t *testing.T) {
	for _, tc := range []struct {
		from, to domain.IntakeOccurrenceState
		want     bool
	}{
		{domain.IntakeOccurrencePresent, domain.IntakeOccurrenceAbsent, true},
		{domain.IntakeOccurrencePresent, domain.IntakeOccurrenceClosed, true},
		{domain.IntakeOccurrenceAbsent, domain.IntakeOccurrenceClosed, true},
		{domain.IntakeOccurrenceClosed, domain.IntakeOccurrenceClosed, true},
		{domain.IntakeOccurrenceAbsent, domain.IntakeOccurrencePresent, false},
		{domain.IntakeOccurrenceClosed, domain.IntakeOccurrencePresent, false},
		{domain.IntakeOccurrenceClosed, domain.IntakeOccurrenceAbsent, false},
		{domain.IntakeOccurrencePresent, domain.IntakeOccurrenceReleased, true},
		{domain.IntakeOccurrenceReleased, domain.IntakeOccurrenceReleased, true},
		{domain.IntakeOccurrenceAbsent, domain.IntakeOccurrenceReleased, false},
		{domain.IntakeOccurrenceClosed, domain.IntakeOccurrenceReleased, false},
		{domain.IntakeOccurrenceReleased, domain.IntakeOccurrencePresent, false},
		{domain.IntakeOccurrenceReleased, domain.IntakeOccurrenceAbsent, false},
		{domain.IntakeOccurrenceReleased, domain.IntakeOccurrenceClosed, false},
	} {
		if got := tc.from.CanTransitionTo(tc.to); got != tc.want {
			t.Errorf("%s -> %s = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestSpecificationSourceValidateRejects(t *testing.T) {
	cases := []struct {
		name string
		want error
		src  domain.SpecificationSource
	}{
		{"empty kind", domain.ErrInvalidSpecificationSourceKind, domain.SpecificationSource{}},
		{"spec arm missing id", domain.ErrEmptyID, domain.SpecificationSource{Kind: domain.SpecificationSourceWorkItemArtifact}},
		{"spec arm with issue", domain.ErrSpecificationSourceInconsistent, domain.SpecificationSource{
			Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: "a",
			IssueSubject: &domain.IssueSubjectRef{Repo: "r", RepositoryID: 1, IssueNumber: 1},
		}},
		{"issue arm with work item", domain.ErrSpecificationSourceInconsistent, domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject, WorkItemArtifactID: "a",
			IssueSubject: &domain.IssueSubjectRef{Repo: "r", RepositoryID: 1, IssueNumber: 1},
		}},
		{"issue arm missing subject", domain.ErrSpecificationSourceInconsistent, domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
		}},
		{"issue arm bad ref", domain.ErrNonPositive, domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject, IssueSubject: &domain.IssueSubjectRef{Repo: "r", RepositoryID: 0, IssueNumber: 1},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.src.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestIntakeOccurrenceValidateRejectsAnInvalidDerivedUpstreamEventID(t *testing.T) {
	o := admittedOccurrence(t)
	o.Admission = nil
	o.Label = "\xff"
	if err := o.Validate(); !errors.Is(err, domain.ErrIntakeOccurrenceInconsistent) {
		t.Fatalf("Validate() = %v, want %v", err, domain.ErrIntakeOccurrenceInconsistent)
	}
}

func TestIntakeOccurrenceAdmissionSubjectNamesTheOccurrencesOwnRepository(t *testing.T) {
	cases := map[string]func(ref *domain.IssueSubjectRef){
		"foreign repo name":     func(ref *domain.IssueSubjectRef) { ref.Repo = "owner/other" },
		"foreign repository id": func(ref *domain.IssueSubjectRef) { ref.RepositoryID = 43 },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			o := admittedOccurrence(t)
			mut(o.Admission.Subject.Source.IssueSubject)
			if err := o.Validate(); !errors.Is(err, domain.ErrIntakeOccurrenceInconsistent) {
				t.Fatalf("Validate() = %v, want %v", err, domain.ErrIntakeOccurrenceInconsistent)
			}
		})
	}
}

func TestIntakeOccurrenceUpstreamEventIDsOfDistinctOccurrencesDiffer(t *testing.T) {
	base := domain.IntakeOccurrence{RepositoryID: 42, IssueNumber: 7, Label: "a", Ordinal: 2}
	variants := map[string]func(o *domain.IntakeOccurrence){
		"repository":         func(o *domain.IntakeOccurrence) { o.RepositoryID = 43 },
		"issue":              func(o *domain.IntakeOccurrence) { o.IssueNumber = 8 },
		"label":              func(o *domain.IntakeOccurrence) { o.Label = "b" },
		"ordinal":            func(o *domain.IntakeOccurrence) { o.Ordinal = 3 },
		"label with a slash": func(o *domain.IntakeOccurrence) { o.Label = "a/2" },
	}
	for name, mut := range variants {
		other := base
		mut(&other)
		if base.UpstreamEventID() == other.UpstreamEventID() {
			t.Errorf("%s: distinct occurrences share upstream-event id %q", name, base.UpstreamEventID())
		}
	}
}

func TestNewIntakeOccurrenceStampsRecordedAtInUTC(t *testing.T) {
	local := intakeTS.In(time.FixedZone("x", 3600))
	o, err := domain.NewIntakeOccurrence("owner/repo", 42, 7, "freeside", 1, local)
	if err != nil {
		t.Fatalf("NewIntakeOccurrence: %v", err)
	}
	if o.RecordedAt.Location() != time.UTC || !o.RecordedAt.Equal(intakeTS) {
		t.Fatalf("RecordedAt = %v, want %v in UTC", o.RecordedAt, intakeTS)
	}
}

func TestIntakeImplementationRunIDIsStableForAnOccurrence(t *testing.T) {
	o := domain.IntakeOccurrence{RepositoryID: 42, IssueNumber: 7, Label: "freeside", Ordinal: 2}
	const want = domain.RunID("run-3b7df0fc213bf7d2b617fe560b89bcb7e35850f0ce3cfb227e0419ac2ac73db1")
	if got := domain.IntakeImplementationRunID(o); got != want {
		t.Fatalf("IntakeImplementationRunID = %q, want %q", got, want)
	}
}
