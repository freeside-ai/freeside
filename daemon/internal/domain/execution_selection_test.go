package domain_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type executionSelectionClosure struct {
	admission  domain.ExecutionAdmission
	selection  domain.AgentSelection
	adapter    domain.AdapterFragment
	route      domain.RouteFragment
	launch     domain.LaunchSpec
	role       domain.StageName
	enrollment domain.ClientEnrollment
	generation domain.EnrollmentGeneration
	identity   domain.AuthIdentity
}

func executionSelectionFixture(t *testing.T) *executionSelectionClosure {
	t.Helper()
	admission, selection, adapter, route, launch, enrollment, generation, identity := selectionClosure(t)
	return &executionSelectionClosure{
		admission: admission, selection: selection, adapter: adapter, route: route, launch: launch,
		role: domain.StageNameReview, enrollment: enrollment, generation: generation, identity: identity,
	}
}

func (c *executionSelectionClosure) resealExecutionSelection(t *testing.T, pinAdapter bool) {
	t.Helper()
	c.adapter.Digest = mustComputeDigest(t, c.adapter.ComputeDigest)
	if pinAdapter {
		c.selection.AdapterDigest = c.adapter.Digest
	}
	c.selection.Digest = mustComputeDigest(t, c.selection.ComputeDigest)
	c.launch.Digest = mustComputeDigest(t, c.launch.ComputeDigest)
	treatment, err := domain.SelectionTreatmentDigest(c.route, c.adapter, c.launch.Digest, c.selection)
	if err != nil {
		t.Fatal(err)
	}
	binding := *c.admission.AgentBinding
	binding.AgentDigest, binding.SelectionDigest = c.selection.Digest, c.selection.Digest
	binding.LaunchDigest, binding.TreatmentDigest = c.launch.Digest, treatment
	c.admission.AgentBinding = &binding
	c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
}

func (c *executionSelectionClosure) checkExecutionSelection() error {
	return domain.ValidateAdmissionSelectionDerivations(
		c.admission, c.selection, c.adapter, c.route, c.launch, c.role,
		c.enrollment, c.generation, c.identity)
}

func TestSelectionDerivationsRefuseEachJoinTheClosureDoesNotHold(t *testing.T) {
	coherent := executionSelectionFixture(t)
	coherent.resealExecutionSelection(t, true)
	if err := coherent.checkExecutionSelection(); err != nil {
		t.Fatalf("resealed coherent closure = %v", err)
	}
	const other = domain.Digest("sha256:9999999999999999999999999999999999999999999999999999999999999999")
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *executionSelectionClosure)
		want error
	}{
		{"a stage role outside the vocabulary", func(_ *testing.T, c *executionSelectionClosure) {
			c.role = "deploy"
		}, domain.ErrInvalidStageName},
		{"a launch for another stage", func(_ *testing.T, c *executionSelectionClosure) {
			c.role = domain.StageNameImplementation
		}, domain.ErrAdmissionDerivationMismatch},
		{"a binding that records another selection", func(t *testing.T, c *executionSelectionClosure) {
			binding := *c.admission.AgentBinding
			binding.AgentDigest, binding.SelectionDigest = other, other
			c.admission.AgentBinding = &binding
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"a binding that records another selection model", func(t *testing.T, c *executionSelectionClosure) {
			binding := *c.admission.AgentBinding
			binding.SelectionModelID = "gpt-0"
			c.admission.AgentBinding = &binding
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"an adapter the selection does not pin", func(t *testing.T, c *executionSelectionClosure) {
			c.adapter.AdapterBuild += "-next"
			c.resealExecutionSelection(t, false)
		}, domain.ErrAdmissionDerivationMismatch},
		{"an effort the adapter cannot send", func(t *testing.T, c *executionSelectionClosure) {
			c.adapter.SendableEfforts = []domain.EffortLevel{domain.EffortLow}
			c.resealExecutionSelection(t, true)
		}, domain.ErrAdmissionDerivationMismatch},
		{"a launch needing a capability the adapter does not declare", func(t *testing.T, c *executionSelectionClosure) {
			c.adapter.LaunchCapabilities = slices.DeleteFunc(slices.Clone(c.adapter.LaunchCapabilities),
				func(capability domain.LaunchCapability) bool { return capability == domain.LaunchCapStructuredOutput })
			c.resealExecutionSelection(t, true)
		}, domain.ErrAdmissionDerivationMismatch},
		{"a binding that names another enrollment", func(t *testing.T, c *executionSelectionClosure) {
			binding := *c.admission.AgentBinding
			binding.EnrollmentID = "enrollment-other"
			c.admission.AgentBinding = &binding
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"an identity that is not the enrollment's", func(_ *testing.T, c *executionSelectionClosure) {
			c.identity.ID = "auth-other"
		}, domain.ErrAdmissionDerivationMismatch},
		{"an admitted identity that is not the enrollment's", func(t *testing.T, c *executionSelectionClosure) {
			admitted := domain.AuthIdentityID("auth-other")
			c.admission.AuthIdentityID = &admitted
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"a credential mode that is not the enrollment's", func(t *testing.T, c *executionSelectionClosure) {
			c.admission.CredentialMode = domain.CredentialLocalTrusted
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"instruction delivery for another vendor", func(t *testing.T, c *executionSelectionClosure) {
			c.admission.StageInputs = vendorInstructionInput(t, domain.AgentVendorClaude).StageInputs
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"a binding that records another harness", func(t *testing.T, c *executionSelectionClosure) {
			binding := *c.admission.AgentBinding
			binding.HarnessClient = domain.HarnessClientClaudeCode
			c.admission.AgentBinding = &binding
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
		{"a binding that records another cost owner", func(t *testing.T, c *executionSelectionClosure) {
			binding := *c.admission.AgentBinding
			binding.CostOwner = "someone-else"
			c.admission.AgentBinding = &binding
			c.admission.ID = mustComputeDigest(t, c.admission.ComputeID)
		}, domain.ErrAdmissionDerivationMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := executionSelectionFixture(t)
			tc.edit(t, c)
			if err := c.admission.Validate(); err != nil {
				t.Fatalf("edited admission Validate = %v, want a well-formed record", err)
			}
			if err := c.checkExecutionSelection(); !errors.Is(err, tc.want) {
				t.Fatalf("ValidateAdmissionSelectionDerivations = %v, want %v", err, tc.want)
			}
		})
	}
}
