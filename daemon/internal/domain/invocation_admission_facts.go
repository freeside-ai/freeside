package domain

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

type AdmissionKind string

const (
	AdmissionKindExecution AdmissionKind = "execution"
	AdmissionKindReview    AdmissionKind = "review"
)

var AllAdmissionKinds = []AdmissionKind{AdmissionKindExecution, AdmissionKindReview}

func (k AdmissionKind) valid() bool {
	switch k {
	case AdmissionKindExecution, AdmissionKindReview:
		return true
	default:
		return false
	}
}

type IndependenceEntry struct {
	WritingRole RoleName        `json:"writing_role"`
	Lineage     LineageRelation `json:"lineage"`
}

type InvocationAdmissionFacts struct {
	InvocationID     InvocationID          `json:"invocation_id"`
	Kind             AdmissionKind         `json:"kind"`
	Role             *RoleName             `json:"role"`
	AdmittedAt       time.Time             `json:"admitted_at"`
	AgentDigest      *Digest               `json:"agent_digest"`
	SelectionSource  *AgentSelectionSource `json:"selection_source"`
	Harness          *HarnessClientKind    `json:"harness"`
	Model            *string               `json:"model"`
	RequestedEffort  *EffortLevel          `json:"requested_effort"`
	NativeEffort     *string               `json:"native_effort"`
	EnrollmentID     *ClientEnrollmentID   `json:"enrollment_id"`
	SelectionModelID *string               `json:"selection_model_id"`
	SelectionEffort  *string               `json:"selection_effort"`
	SelectionDigest  *Digest               `json:"selection_digest"`
	CostOwner        *string               `json:"cost_owner"`
	LineageGroup     *string               `json:"lineage_group"`
	CredentialMode   *CredentialMode       `json:"credential_mode"`
	EgressProfile    *EgressProfile        `json:"egress_profile"`
	OperatingMode    *OperatingMode        `json:"operating_mode"`
	IsolationClass   *string               `json:"isolation_class"`
	ExecutionHostID  *ExecutionHostID      `json:"execution_host_id"`
	Independence     []IndependenceEntry   `json:"independence"`
}

func AdmittedFactsOfExecution(a ExecutionAdmission, role RoleName) InvocationAdmissionFacts {
	facts := InvocationAdmissionFacts{
		InvocationID: a.InvocationID, Kind: AdmissionKindExecution,
		Role: recorded(role), AdmittedAt: a.AdmittedAt,
		CredentialMode: recorded(a.CredentialMode), EgressProfile: recorded(a.EgressProfile),
		OperatingMode: recorded(a.OperatingMode), IsolationClass: recorded(a.Backend),
		ExecutionHostID: new(a.Host()),
	}
	if a.AgentBinding != nil {
		facts.withBinding(*a.AgentBinding)
	}
	return facts
}

func AdmittedFactsOfReview(a ReviewAdmission, writerLineage map[RoleName]string) InvocationAdmissionFacts {
	facts := InvocationAdmissionFacts{
		InvocationID: a.InvocationID, Kind: AdmissionKindReview,
		Role: recorded(a.Role), AdmittedAt: a.AdmittedAt,
		IsolationClass: new(string(a.Class())), ExecutionHostID: new(a.Host()),
	}
	facts.withBinding(a.AgentBinding)
	facts.LineageGroup = recorded(a.LineageGroup)
	facts.Independence = make([]IndependenceEntry, 0, len(WritingRoles))
	for _, writer := range WritingRoles {
		facts.Independence = append(facts.Independence, IndependenceEntry{
			WritingRole: writer, Lineage: CompareLineage(a.LineageGroup, writerLineage[writer]),
		})
	}
	return facts
}

func (f *InvocationAdmissionFacts) withBinding(b AdmissionAgentBinding) {
	f.AgentDigest = recorded(b.AgentDigest)
	f.SelectionSource = recorded(b.SelectionSource)
	f.Harness = recorded(b.HarnessClient)
	f.Model = recorded(b.RouteModelID)
	f.RequestedEffort = recorded(b.RequestedEffort)
	f.NativeEffort = recorded(b.NativeEffort)
	f.CostOwner = recorded(b.CostOwner)
	f.LineageGroup = recorded(b.LineageGroup)
	if b.SelectionDigest != "" {
		f.EnrollmentID = recorded(b.EnrollmentID)
		f.SelectionModelID = recorded(b.SelectionModelID)
		f.SelectionEffort = recorded(b.SelectionEffort)
		f.SelectionDigest = recorded(b.SelectionDigest)
	}
}

func recorded[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}

func cloneAdmissionFacts(facts *InvocationAdmissionFacts) *InvocationAdmissionFacts {
	if facts == nil {
		return nil
	}
	cloned := *facts
	cloned.Role = clonePtr(facts.Role)
	cloned.AgentDigest = clonePtr(facts.AgentDigest)
	cloned.SelectionSource = clonePtr(facts.SelectionSource)
	cloned.Harness = clonePtr(facts.Harness)
	cloned.Model = clonePtr(facts.Model)
	cloned.RequestedEffort = clonePtr(facts.RequestedEffort)
	cloned.NativeEffort = clonePtr(facts.NativeEffort)
	cloned.CostOwner = clonePtr(facts.CostOwner)
	cloned.LineageGroup = clonePtr(facts.LineageGroup)
	cloned.EnrollmentID = clonePtr(facts.EnrollmentID)
	cloned.SelectionModelID = clonePtr(facts.SelectionModelID)
	cloned.SelectionEffort = clonePtr(facts.SelectionEffort)
	cloned.SelectionDigest = clonePtr(facts.SelectionDigest)
	cloned.CredentialMode = clonePtr(facts.CredentialMode)
	cloned.EgressProfile = clonePtr(facts.EgressProfile)
	cloned.OperatingMode = clonePtr(facts.OperatingMode)
	cloned.IsolationClass = clonePtr(facts.IsolationClass)
	cloned.ExecutionHostID = clonePtr(facts.ExecutionHostID)
	cloned.Independence = slices.Clone(facts.Independence)
	return &cloned
}

func CompareAdmissionFacts(a, b InvocationAdmissionFacts) int {
	return cmp.Or(a.AdmittedAt.Compare(b.AdmittedAt), cmp.Compare(a.InvocationID, b.InvocationID))
}

func (f InvocationAdmissionFacts) Validate() error {
	fail := func(field string, value any) error {
		return fmt.Errorf("invocation %q admission facts %s %v: %w",
			f.InvocationID, field, value, ErrAdmissionFactsInconsistent)
	}
	switch {
	case f.InvocationID == "":
		return fmt.Errorf("invocation admission facts invocation_id: %w", ErrEmptyID)
	case !f.Kind.valid():
		return fail("kind", f.Kind)
	case f.AdmittedAt.IsZero() || f.AdmittedAt.Location() != time.UTC:
		return fail("admitted_at", f.AdmittedAt)
	case f.Role != nil && !f.Role.valid():
		return fail("role", *f.Role)
	case f.SelectionSource != nil && !f.SelectionSource.valid():
		return fail("selection_source", *f.SelectionSource)
	case f.Harness != nil && !f.Harness.valid():
		return fail("harness", *f.Harness)
	case f.RequestedEffort != nil && !f.RequestedEffort.valid():
		return fail("requested_effort", *f.RequestedEffort)
	case f.CredentialMode != nil && !f.CredentialMode.valid():
		return fail("credential_mode", *f.CredentialMode)
	case f.EgressProfile != nil && !f.EgressProfile.valid():
		return fail("egress_profile", *f.EgressProfile)
	case f.OperatingMode != nil && !f.OperatingMode.valid():
		return fail("operating_mode", *f.OperatingMode)
	case f.ExecutionHostID != nil && *f.ExecutionHostID == "":
		return fail("execution_host_id", *f.ExecutionHostID)
	case (f.Kind == AdmissionKindReview) != (f.Independence != nil):
		return fail("independence", f.Independence)
	}
	for _, entry := range f.Independence {
		if !entry.WritingRole.valid() || entry.Lineage.Validate() != nil {
			return fail("independence entry", entry)
		}
	}
	return nil
}
