package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAdmittedFactsOfReviewIndependence(t *testing.T) {
	t.Parallel()
	review, _, _, _, _, _, _ := reviewAdmissionClosure(t)
	review.LineageGroup = "openai"
	cases := []struct {
		name    string
		review  string
		writers map[domain.RoleName]string
		want    []domain.LineageRelation
	}{
		{
			"matched and differed", "openai",
			map[domain.RoleName]string{domain.RoleImplementer: "openai", domain.RoleRemediator: "anthropic"},
			[]domain.LineageRelation{domain.LineageMatched, domain.LineageDiffered},
		},
		{
			"no writer admissions", "openai", nil,
			[]domain.LineageRelation{domain.LineageUnknown, domain.LineageUnknown},
		},
		{
			"writer without a recorded lineage", "openai",
			map[domain.RoleName]string{domain.RoleImplementer: ""},
			[]domain.LineageRelation{domain.LineageUnknown, domain.LineageUnknown},
		},
		{
			"reviewer of unknown lineage", "",
			map[domain.RoleName]string{domain.RoleImplementer: "openai"},
			[]domain.LineageRelation{domain.LineageUnknown, domain.LineageUnknown},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			admission := review
			admission.LineageGroup = tc.review
			facts := domain.AdmittedFactsOfReview(admission, tc.writers)
			if err := facts.Validate(); err != nil {
				t.Fatal(err)
			}
			if len(facts.Independence) != len(domain.WritingRoles) {
				t.Fatalf("independence = %+v, want one entry per writing role", facts.Independence)
			}
			for i, entry := range facts.Independence {
				if entry.WritingRole != domain.WritingRoles[i] || entry.Lineage != tc.want[i] {
					t.Fatalf("independence[%d] = %+v, want %s %s", i, entry, domain.WritingRoles[i], tc.want[i])
				}
			}
			if (facts.LineageGroup == nil) != (tc.review == "") {
				t.Fatalf("lineage_group = %v for recorded %q", facts.LineageGroup, tc.review)
			}
		})
	}
}

func TestInvocationAdmissionFactsValidate(t *testing.T) {
	t.Parallel()
	execution, _, _, _, _, _, _, _ := selectionClosure(t)
	review, _, _, _, _, _, _ := reviewAdmissionClosure(t)
	for _, kind := range domain.AllAdmissionKinds {
		facts := domain.AdmittedFactsOfExecution(execution, domain.RoleImplementer)
		if kind == domain.AdmissionKindReview {
			facts = domain.AdmittedFactsOfReview(review, nil)
		}
		if err := facts.Validate(); err != nil {
			t.Fatalf("%s facts = %v", kind, err)
		}
	}
	bogusRole := domain.RoleName("auditor-of-auditors")
	bogusHarness := domain.HarnessClientKind("pi")
	cases := []struct {
		name   string
		mutate func(*domain.InvocationAdmissionFacts)
	}{
		{"unknown kind", func(f *domain.InvocationAdmissionFacts) { f.Kind = "inference" }},
		{"unknown role", func(f *domain.InvocationAdmissionFacts) { f.Role = &bogusRole }},
		{"unknown harness", func(f *domain.InvocationAdmissionFacts) { f.Harness = &bogusHarness }},
		{"unknown selection source", func(f *domain.InvocationAdmissionFacts) {
			f.SelectionSource = new(domain.AgentSelectionSource("intake"))
		}},
		{"no admission instant", func(f *domain.InvocationAdmissionFacts) { f.AdmittedAt = time.Time{} }},
		{"admission instant not UTC", func(f *domain.InvocationAdmissionFacts) {
			f.AdmittedAt = f.AdmittedAt.In(time.FixedZone("east", 3600))
		}},
		{"empty host", func(f *domain.InvocationAdmissionFacts) { f.ExecutionHostID = new(domain.ExecutionHostID("")) }},
		{"independence on a writer", func(f *domain.InvocationAdmissionFacts) {
			f.Independence = []domain.IndependenceEntry{{WritingRole: domain.RoleImplementer, Lineage: domain.LineageMatched}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := domain.AdmittedFactsOfExecution(execution, domain.RoleImplementer)
			tc.mutate(&facts)
			if err := facts.Validate(); !errors.Is(err, domain.ErrAdmissionFactsInconsistent) {
				t.Fatalf("Validate = %v, want %v", err, domain.ErrAdmissionFactsInconsistent)
			}
		})
	}
	t.Run("review without independence", func(t *testing.T) {
		t.Parallel()
		facts := domain.AdmittedFactsOfReview(review, nil)
		facts.Independence = nil
		if err := facts.Validate(); !errors.Is(err, domain.ErrAdmissionFactsInconsistent) {
			t.Fatalf("Validate = %v, want %v", err, domain.ErrAdmissionFactsInconsistent)
		}
	})
}

func TestAdmittedFactsHost(t *testing.T) {
	t.Parallel()
	execution, _, _, _, _, _, _, _ := selectionClosure(t)
	review, _, _, _, _, _, _ := reviewAdmissionClosure(t)
	if execution.ExecutionHostID != "" {
		t.Fatalf("fixture admission records host %q, want none", execution.ExecutionHostID)
	}
	stored := domain.AdmittedFactsOfExecution(execution, domain.RoleImplementer)
	if stored.ExecutionHostID == nil || *stored.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("stored admission facts host = %v, want %q", stored.ExecutionHostID, domain.DaemonHostID)
	}
	hosted := execution
	hosted.ExecutionHostID = "mac-studio"
	if facts := domain.AdmittedFactsOfExecution(hosted, domain.RoleImplementer); facts.ExecutionHostID == nil ||
		*facts.ExecutionHostID != "mac-studio" {
		t.Fatalf("hosted admission facts host = %v, want mac-studio", facts.ExecutionHostID)
	}
	warded := domain.AdmittedFactsOfReview(review, nil)
	if warded.ExecutionHostID == nil || *warded.ExecutionHostID != domain.DaemonHostID ||
		warded.IsolationClass == nil || *warded.IsolationClass != string(domain.BackendFreshVMReadOnlyVolumeHandoff) {
		t.Fatalf("warded review facts = host %v class %v, want the ward on the daemon's host",
			warded.ExecutionHostID, warded.IsolationClass)
	}
	cordonedReview := review
	cordonedReview.RunnerClass = domain.BackendCordonedHostProcess
	cordonedReview.ExecutionHostID = domain.DaemonHostID
	cordoned := domain.AdmittedFactsOfReview(cordonedReview, nil)
	if err := cordoned.Validate(); err != nil {
		t.Fatalf("cordoned review facts: Validate = %v", err)
	}
	if cordoned.IsolationClass == nil || *cordoned.IsolationClass != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("cordoned review facts class = %v, want %s", cordoned.IsolationClass, domain.BackendCordonedHostProcess)
	}
	snapshot := stored
	snapshot.ExecutionHostID = nil
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("execution facts without a host: Validate = %v", err)
	}
}

func TestExecutionFailureAdmittedFacts(t *testing.T) {
	t.Parallel()
	execution, _, _, _, _, _, _, _ := selectionClosure(t)
	review, _, _, _, _, _, _ := reviewAdmissionClosure(t)
	writer := domain.AdmittedFactsOfExecution(execution, domain.RoleImplementer)
	failure := domain.ExecutionFailureFacts{
		Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseQuota,
		Stage: domain.StageNameImplementation, InvocationID: execution.InvocationID, Admitted: &writer,
	}
	if err := failure.Validate(); err != nil {
		t.Fatalf("admitted facts of the failed invocation = %v", err)
	}
	other := failure
	other.InvocationID = "inv-other"
	if err := other.Validate(); !errors.Is(err, domain.ErrCardFactInconsistent) {
		t.Fatalf("another invocation's facts = %v, want %v", err, domain.ErrCardFactInconsistent)
	}
	reviewer := domain.AdmittedFactsOfReview(review, nil)
	reviewer.InvocationID = execution.InvocationID
	ofReview := failure
	ofReview.Admitted = &reviewer
	if err := ofReview.Validate(); !errors.Is(err, domain.ErrCardFactInconsistent) {
		t.Fatalf("a review's facts = %v, want %v", err, domain.ErrCardFactInconsistent)
	}
}

func TestAdmittedFactsLeaveUnrecordedFieldsNull(t *testing.T) {
	t.Parallel()
	execution, _, _, _, _, _, _, _ := selectionClosure(t)
	review, _, _, _, _, _, _ := reviewAdmissionClosure(t)
	legacy := execution
	legacy.AgentBinding = nil
	facts := domain.AdmittedFactsOfExecution(legacy, "")
	if facts.Role != nil {
		t.Errorf("role = %q for a recording that names none, want null", *facts.Role)
	}
	if facts.AgentDigest != nil || facts.Harness != nil || facts.Model != nil || facts.CostOwner != nil || facts.LineageGroup != nil {
		t.Errorf("facts of an admission with no agent binding carry agent fields: %+v", facts)
	}
	beforeHarness := execution
	binding := *execution.AgentBinding
	binding.HarnessClient = ""
	binding.LineageGroup = ""
	binding.CostOwner = ""
	beforeHarness.AgentBinding = &binding
	facts = domain.AdmittedFactsOfExecution(beforeHarness, domain.RoleImplementer)
	if facts.Harness != nil || facts.LineageGroup != nil || facts.CostOwner != nil {
		t.Errorf("binding with no harness, lineage group, or cost owner read as harness %v, lineage %v, cost owner %v",
			facts.Harness, facts.LineageGroup, facts.CostOwner)
	}
	facts = domain.AdmittedFactsOfReview(review, nil)
	if facts.CredentialMode != nil || facts.EgressProfile != nil || facts.OperatingMode != nil {
		t.Errorf("review facts carry execution-only fields: %+v", facts)
	}
}

func TestAdmittedFactsSelectionTupleIsNullTogetherBeforeSelections(t *testing.T) {
	t.Parallel()
	execution, _, _, _, _, _, _, _ := selectionClosure(t)
	binding := *execution.AgentBinding
	binding.EnrollmentID = "enrollment-1"
	binding.SelectionDigest = ""
	binding.SelectionModelID = ""
	binding.SelectionEffort = ""
	execution.AgentBinding = &binding
	facts := domain.AdmittedFactsOfExecution(execution, domain.RoleImplementer)
	if facts.EnrollmentID != nil || facts.SelectionModelID != nil || facts.SelectionEffort != nil || facts.SelectionDigest != nil {
		t.Fatalf("binding admitted before selections read a partial selection tuple: enrollment %v, model %v, effort %v, digest %v",
			facts.EnrollmentID, facts.SelectionModelID, facts.SelectionEffort, facts.SelectionDigest)
	}
}
