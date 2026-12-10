package engine

import (
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestBuildAdmissionRefusesAnAgentClosureItsOfferDisagreesWith(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	admitted, _, ok, err := f.engine.admitAttempt(t.Context(), f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !ok {
		t.Fatalf("admit = %t, %v", ok, err)
	}
	agent, err := resolveAgentAdmission(t.Context(), f.store, *f.engine.admission.environment.Agents,
		f.run.ID, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff, admitted.StageInputs.PromptPackageDigest, admitted.AdmittedAt)
	if err != nil {
		t.Fatal(err)
	}
	input := domain.ExecutionAdmissionInput{
		InvocationID: admitted.InvocationID, RunID: admitted.RunID, StageID: admitted.StageID,
		AttemptID: admitted.AttemptID, Backend: admitted.Backend, Capabilities: admitted.Capabilities,
		BackendConfigurationDigest: admitted.BackendConfigurationDigest, OperatingMode: admitted.OperatingMode,
		CredentialMode: admitted.CredentialMode, EgressProfile: admitted.EgressProfile,
		CapabilityManifestDigest: admitted.CapabilityManifestDigest, ImageRef: admitted.ImageRef,
		SpecDigest: admitted.SpecDigest, PolicyDigest: admitted.PolicyDigest, InputDigest: admitted.InputDigest,
		StageInputs: admitted.StageInputs, Base: admitted.Base, Workspace: admitted.Workspace,
		AuthIdentityID: admitted.AuthIdentityID, TrustProfileDigest: admitted.TrustProfileDigest,
		BackupEncryptionWaiver: admitted.BackupEncryptionWaiver, AgentBinding: admitted.AgentBinding,
		WorkspaceHydration: admitted.WorkspaceHydration, SettingsRevisions: admitted.SettingsRevisions,
		RecipeBinding: admitted.RecipeBinding, ExecutionHostID: admitted.ExecutionHostID,
		AdmittedAt: admitted.AdmittedAt,
	}
	if _, err := f.engine.buildAdmission(t.Context(), input, &agent, false); err != nil {
		t.Fatalf("the admitted offer rebuilt against its own closure: %v", err)
	}
	agent.enrollment.CredentialMode = domain.CredentialAPIKeyIsolated
	if _, err := f.engine.buildAdmission(t.Context(), input, &agent, false); !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
		t.Fatalf("offer against a closure whose enrollment disagrees = %v; want ErrAdmissionDerivationMismatch", err)
	}
}
