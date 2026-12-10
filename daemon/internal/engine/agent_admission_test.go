package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

const (
	agentTestInterimVolume    = "claude-interim-auth"
	agentTestGenerationVolume = "claude-generation-auth"
	agentTestInputArtifact    = domain.ArtifactID("input-1")
)

var (
	agentTestAt     = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	agentTestEgress = []string{"api.anthropic.com:443"}
)

func agentTestDigest(fill string) domain.Digest {
	return domain.Digest("sha256:" + strings.Repeat(fill, 64))
}

type agentAdmissionFixture struct {
	engine     *Engine
	store      *store.Store
	storePath  string
	adapters   *wardstore.Adapters
	selection  AgentSelection
	identity   domain.AuthIdentity
	enrollment domain.ClientEnrollment
	generation domain.EnrollmentGeneration
	run        domain.Run
	binding    invocationBinding
	stage      domain.Stage
	names      map[string]domain.TaskLineSelection
}

var agentTestPrompts = map[domain.RoleName]agentbaseline.Prompt{
	domain.RoleSpecifier:   {Name: "specifier", Digest: agentTestDigest("7")},
	domain.RoleImplementer: {Name: "implementer", Digest: agentTestDigest("3")},
	domain.RoleRemediator:  {Name: "remediator", Digest: agentTestDigest("8")},
}

func agentTestWriters() map[domain.RoleName]agentbaseline.Selection {
	return map[domain.RoleName]agentbaseline.Selection{
		domain.RoleSpecifier:   {Model: "claude-specifier-test", Effort: domain.EffortHigh},
		domain.RoleImplementer: {Model: "claude-implementer-test", Effort: domain.EffortHigh},
		domain.RoleRemediator:  {Model: "claude-implementer-test", Effort: domain.EffortHigh},
	}
}

const (
	agentTestWriterAgent    = "claude-code-implementer"
	agentTestSpecifierAgent = "claude-code-specifier"
)

const agentTestWriterLine = agentTestEnrollment + "/claude-implementer-test/high"

const agentTestEnrollment = "claude-main/claude_code"

func agentTestProof(
	t *testing.T, class domain.RunnerBackendClass, launch *domain.StageName, outcome domain.ConformanceOutcome,
) domain.AdapterConformance {
	t.Helper()
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	input := domain.AdapterConformanceInput{
		AdapterDigest: adapter.Digest, RunnerClass: class, Launch: launch,
		Outcome: outcome, ProvedAt: agentTestAt.Add(-time.Minute),
	}
	if outcome == domain.ConformancePassed {
		input.ProvedCapabilities = domain.LaunchCapabilitiesProvableUnder(class, domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapMutationTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract))
	}
	record, err := domain.NewAdapterConformance(input)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f *agentAdmissionFixture) recordProof(t *testing.T, record domain.AdapterConformance) {
	t.Helper()
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(t.Context(), record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func newAgentAdmissionFixture(t *testing.T) *agentAdmissionFixture {
	t.Helper()
	implementation := domain.StageNameImplementation
	return newAgentAdmissionFixtureProving(t,
		agentTestProof(t, domain.BackendFreshVMReadOnlyVolumeHandoff, nil, domain.ConformancePassed),
		agentTestProof(t, domain.BackendCordonedHostProcess, &implementation, domain.ConformancePassed))
}

func newAgentAdmissionFixtureProving(t *testing.T, proofs ...domain.AdapterConformance) *agentAdmissionFixture {
	t.Helper()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "store.db")
	st := storetest.Open(t, storePath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	adapters, err := wardstore.New(st)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := signet.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	f := &agentAdmissionFixture{store: st, storePath: storePath, adapters: adapters}
	f.identity = domain.AuthIdentity{
		ID: "claude-main", Provider: "claude", AccountBinding: "acct-fixture-0001",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: agentTestInterimVolume, RefreshStrategy: domain.RefreshExternal,
		},
	}
	f.enrollment = domain.ClientEnrollment{
		ID: agentTestEnrollment, AuthIdentityID: f.identity.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: "anthropic-subscription",
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, AccountBinding: f.identity.AccountBinding,
	}
	manifest := agentTestDigest("5")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, f.identity, agentTestAt.Add(-4*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, f.enrollment, agentTestAt.Add(-3*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, f.identity.ID, "inv-adopt",
			&domain.LeaseGenerationBinding{
				EnrollmentID: f.enrollment.ID, Generation: 0,
				AuthStoreVolume: agentTestGenerationVolume, StoreManifestDigest: new(manifest),
			}, agentTestAt.Add(-2*time.Minute), agentTestAt.Add(10*time.Minute))
		if err != nil {
			return err
		}
		f.generation, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: f.enrollment.ID, AuthStoreVolume: agentTestGenerationVolume,
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence,
			AccountBinding: f.identity.AccountBinding, RecordedAt: agentTestAt.Add(-time.Minute),
		}, agentTestAt.Add(-time.Minute))
		if err != nil {
			return err
		}
		for _, proof := range proofs {
			if _, err := tx.RecordAdapterConformance(ctx, proof); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: f.enrollment, Writers: agentTestWriters(), TermsBasisDate: "2026-08-01",
		Prompts: agentTestPrompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := agenttree.Revision(files)
	if err != nil {
		t.Fatal(err)
	}
	if tree, err = agenttree.Parse(files); err != nil {
		t.Fatal(err)
	}
	f.selection = AgentSelection{
		Tree: tree, LineupRevision: revision, Launch: agentbaseline.RoleLaunch,
		EffectiveEgress: slices.Clone(agentTestEgress), AttemptBudget: time.Hour, ExpiryMargin: 5 * time.Minute,
	}
	vendorPath := filepath.Join(t.TempDir(), "CLAUDE.md")
	if err := os.WriteFile(vendorPath, []byte("# Host instructions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.run = seedRunPolicy(t, st, domain.Run{
		ID: "run-1", ProjectID: "project-1", SpecDigest: agentTestDigest("4"),
	}, nil)
	f.stage = domain.Stage{ID: productionStageID(f.run.ID), RunID: f.run.ID, Name: productionStageName}
	input, err := domain.NewArtifact(domain.ArtifactInput{
		ID: agentTestInputArtifact, Type: domain.ArtifactKindEvidence, Digest: agentTestDigest("1"),
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: "inv-producer",
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, input) }); err != nil {
		t.Fatal(err)
	}
	invocation, err := domain.NewAgentInvocation(
		productionInvocationID(f.run.ID), []domain.ArtifactID{agentTestInputArtifact}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.binding = invocationBinding{run: f.run, invocation: invocation}
	selection := f.selection
	f.engine = &Engine{
		store: st, signet: signet.NewService(st, signet.WithBlobStore(blobs)),
		specification: &specificationWorkflow{
			promptPackage: agentTestPrompts[domain.RoleSpecifier].Digest, blobs: blobs,
		},
		productionPublication: &productionPublicationWorkflow{
			remediationPromptPackage: agentTestPrompts[domain.RoleRemediator].Digest,
		},
		admission: &admitter{
			backend: stageInputBackend{},
			floor:   []exec.Capability{exec.CapPostExitExport},
			environment: AdmissionEnvironment{
				OperatingMode:       domain.ModeAttendedDev,
				CredentialMode:      domain.CredentialSubscriptionContained,
				EgressProfile:       domain.EgressProviderOnly,
				ImageRef:            domain.ImageRef("agent@sha256:" + strings.Repeat("ab", 32)),
				PromptPackageDigest: agentTestPrompts[domain.RoleImplementer].Digest,
				VendorInstructions: VendorInstructionConfig{
					Vendor:   domain.AgentVendorClaude,
					Delivery: domain.VendorInstructionDeliveryAppendFile,
					HostPath: vendorPath,
				},
				Base: domain.BaseRevision{
					Repo: "owner/repo", RepositoryID: 1, BaseRef: "refs/heads/main", BaseSHA: "deadbeef",
				},
				Workspace: "workspace-1", Agents: &selection,
				EnforceableEgressProfiles: []domain.EgressProfile{domain.EgressProviderOnly},
			},
			now: func() time.Time { return agentTestAt },
		},
	}
	setExecutionMode(f.engine, new(domain.ExecutionModeWard))
	for name, role := range map[string]domain.RoleName{
		agentTestWriterAgent: domain.RoleImplementer, agentTestSpecifierAgent: domain.RoleSpecifier,
	} {
		line, err := lineupLine(tree, role)
		if err != nil {
			t.Fatal(err)
		}
		f.nameSelection(name, line.TaskLineSelection())
	}
	return f
}

func (f *agentAdmissionFixture) nameSelection(name string, selection domain.TaskLineSelection) {
	if f.names == nil {
		f.names = map[string]domain.TaskLineSelection{}
	}
	f.names[name] = selection
}

func (f *agentAdmissionFixture) record(t *testing.T, admission domain.ExecutionAdmission) {
	t.Helper()
	ctx := context.Background()
	run := f.run
	stage := f.stage
	stage.Attempts = []domain.Attempt{{
		ID: admission.AttemptID, StageID: stage.ID, Number: 1, InvocationID: admission.InvocationID,
	}}
	run.Stages = []domain.Stage{stage}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("record admission: %v", err)
	}
}

func TestLineupAdmissionBindsTheRolesAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	admission, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted {
		t.Fatalf("admitAttempt = %t, %v", admitted, err)
	}
	binding := admission.AgentBinding
	if binding == nil {
		t.Fatal("a lineup admission recorded no agent binding")
	}
	lineup, err := f.selection.Tree.ResolveLineup()
	if err != nil {
		t.Fatal(err)
	}
	line, _ := lineup.Line(domain.RoleImplementer)
	launch, err := agentbaseline.RoleLaunch(domain.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if !binding.SelectionAdmitted() || binding.SelectionModelID != line.Names.Model ||
		binding.LaunchDigest != launch.Digest ||
		binding.LineupRevision != f.selection.LineupRevision ||
		binding.EnrollmentID != f.enrollment.ID || binding.EnrollmentGeneration != f.generation.Ordinal ||
		*binding.StoreManifestDigest != *f.generation.StoreManifestDigest || binding.AuthStoreVolume != "" ||
		binding.PricingRevision != "" ||
		!slices.Equal(binding.EffectiveEgress, agentTestEgress) {
		t.Fatalf("agent binding = %+v", *binding)
	}
	if admission.AuthIdentityID == nil || *admission.AuthIdentityID != f.identity.ID ||
		admission.CredentialMode != f.enrollment.CredentialMode {
		t.Fatalf("admitted identity %v mode %q, want the enrollment's", admission.AuthIdentityID, admission.CredentialMode)
	}
	spec := exec.StartSpecFromAdmission(admission)
	if spec.AuthIdentityID != f.identity.ID || spec.RouteModelID != binding.RouteModelID ||
		spec.NativeEffort != binding.NativeEffort {
		t.Fatalf("start spec = identity %q model %q effort %q", spec.AuthIdentityID, spec.RouteModelID, spec.NativeEffort)
	}

	f.record(t, admission)
	volume, err := f.adapters.Leaser.AuthStoreVolume(ctx, f.identity.ID, admission.InvocationID)
	if err != nil || volume != agentTestGenerationVolume {
		t.Fatalf("agent-bound volume = %q, %v; want %q", volume, err, agentTestGenerationVolume)
	}
	if _, err := f.adapters.Leaser.AuthStoreVolume(ctx, "another-identity", admission.InvocationID); !errors.Is(
		err, domain.ErrAdmissionDerivationMismatch) {
		t.Fatalf("volume under another identity = %v, want a derivation mismatch", err)
	}
	volume, err = f.adapters.Leaser.AuthStoreVolume(ctx, f.identity.ID, "inv-refresh")
	if err != nil || volume != agentTestInterimVolume {
		t.Fatalf("unadmitted holder volume = %q, %v; want %q", volume, err, agentTestInterimVolume)
	}
}

func TestFlagSelectedAdmissionStillAdmitsAnAdoptedIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	identity := f.identity.ID
	f.engine.admission.environment.Agents = nil
	f.engine.admission.environment.AuthIdentityID = &identity
	admission, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted {
		t.Fatalf("admitAttempt = %t, %v", admitted, err)
	}
	if admission.AgentBinding != nil || admission.AuthIdentityID == nil || *admission.AuthIdentityID != identity {
		t.Fatalf("flag-selected admission = binding %v identity %v", admission.AgentBinding, admission.AuthIdentityID)
	}
	f.record(t, admission)
	volume, err := f.adapters.Leaser.AuthStoreVolume(ctx, identity, admission.InvocationID)
	if err != nil || volume != agentTestInterimVolume {
		t.Fatalf("legacy volume = %q, %v; want %q", volume, err, agentTestInterimVolume)
	}
}

func TestLineupAdmissionPicksTheRoleFromTheAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	launchDigest := func(role domain.RoleName) domain.Digest {
		t.Helper()
		launch, err := agentbaseline.RoleLaunch(role)
		if err != nil {
			t.Fatal(err)
		}
		return launch.Digest
	}
	remediationID := remediationInvocationID(f.run.ID, 1)
	cases := []struct {
		name       string
		stage      domain.Stage
		invocation domain.InvocationID
		role       domain.RoleName
	}{
		{
			"specification",
			domain.Stage{ID: specificationStageID(f.run.ID), Name: specificationStageName},
			"inv-specification", domain.RoleSpecifier,
		},
		{
			"remediation",
			domain.Stage{ID: remediationStageID(f.run.ID, 1), Name: productionStageName},
			remediationID, domain.RoleRemediator,
		},
		{
			"operator feedback",
			domain.Stage{ID: operatorFeedbackStageID("inv-feedback"), Name: productionStageName},
			"inv-feedback", domain.RoleRemediator,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding := f.binding
			inputs := []domain.ArtifactID{agentTestInputArtifact}
			var conversationID *domain.ConversationID
			prefix := 0
			if tc.role == domain.RoleSpecifier {
				message, err := domain.NewMessage(
					"message-1", "conversation-1", domain.AuthorUser, "please specify", nil, agentTestAt)
				if err != nil {
					t.Fatal(err)
				}
				conversation, _ := domain.Conversation{ID: "conversation-1", Status: domain.ConversationIdle}.Append(message)
				binding.conversation = conversation
				inputs, conversationID, prefix = nil, &conversation.ID, 1
			}
			invocation, err := domain.NewAgentInvocation(tc.invocation, inputs, conversationID, prefix)
			if err != nil {
				t.Fatal(err)
			}
			binding.invocation = invocation
			admission, _, admitted, err := f.engine.admitAttempt(ctx, binding, tc.stage, tc.invocation)
			if err != nil || !admitted || admission.AgentBinding == nil {
				t.Fatalf("admitAttempt = %t, %v", admitted, err)
			}
			if admission.AgentBinding.LaunchDigest != launchDigest(tc.role) ||
				admission.StageInputs.PromptPackageDigest != agentTestPrompts[tc.role].Digest {
				t.Fatalf("admission launch %s prompt %s, want role %s",
					admission.AgentBinding.LaunchDigest, admission.StageInputs.PromptPackageDigest, tc.role)
			}
			if admission.AgentBinding.SelectionSource != domain.AgentSelectionSourceLineup ||
				admission.AgentBinding.SelectionRecordID != "" {
				t.Fatalf("admission selection = %q %q, want the lineup and no record",
					admission.AgentBinding.SelectionSource, admission.AgentBinding.SelectionRecordID)
			}
		})
	}

	other, err := domain.NewAgentInvocation("inv-other", []domain.ArtifactID{agentTestInputArtifact}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	binding := f.binding
	binding.invocation = other
	if _, _, admitted, err := f.engine.admitAttempt(
		ctx, binding, domain.Stage{ID: "stage-other", Name: "verify"}, other.ID,
	); admitted || !errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("non-ward stage = %t, %v", admitted, err)
	} else {
		assertAdmissionDetail(t, err, domain.AdmissionCheckAgentRole, "", nil)
	}
}

func TestLineupAdmissionRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementerPrompt := agentTestPrompts[domain.RoleImplementer].Digest
	cases := []struct {
		name     string
		prompt   domain.Digest
		at       time.Time
		mutate   func(t *testing.T, f *agentAdmissionFixture, selection *AgentSelection)
		want     string
		check    domain.AdmissionCheck
		named    bool
		unserved *domain.AdmissionUnserved
	}{
		{
			name:   "the attempt runs a prompt the line does not select",
			prompt: agentTestDigest("9"), want: "the lineup selects prompt",
			check: domain.AdmissionCheckAgentPrompt, named: true,
		},
		{
			name: "the identity is disabled",
			mutate: func(t *testing.T, f *agentAdmissionFixture, _ *AgentSelection) {
				disabled := f.identity
				disabled.Enabled = false
				if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
					return tx.RecordAuthIdentity(ctx, disabled, agentTestAt)
				}); err != nil {
					t.Fatal(err)
				}
			},
			want:  "is disabled",
			check: domain.AdmissionCheckAgentResolution,
		},
		{
			name: "a provider endpoint outside the route",
			mutate: func(_ *testing.T, _ *agentAdmissionFixture, selection *AgentSelection) {
				selection.EffectiveEgress = []string{"api.anthropic.com:443", "example.com:443"}
			},
			want:  "outside the route's inference authorities",
			check: domain.AdmissionCheckAgentEgressAuthority, named: true,
		},
		{
			name: "the line names an enrollment the store lacks",
			mutate: func(_ *testing.T, _ *agentAdmissionFixture, selection *AgentSelection) {
				lineup := slices.Clone(selection.Tree.Lineup)
				for i := range lineup {
					lineup[i].Selection.Names.Enrollment = "absent/claude_code"
				}
				selection.Tree.Lineup = lineup
			},
			want:     "its enrollment cannot be read",
			check:    domain.AdmissionCheckAgentResolution,
			unserved: &domain.AdmissionUnserved{Part: domain.AgentSelectionPartEnrollment},
		},
		{
			name: "the launch source refuses the role",
			mutate: func(_ *testing.T, _ *agentAdmissionFixture, selection *AgentSelection) {
				selection.Launch = func(domain.RoleName) (domain.LaunchSpec, error) {
					return domain.LaunchSpec{}, errors.New("no launch")
				}
			},
			want:  "no launch",
			check: domain.AdmissionCheckAgentLaunch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentAdmissionFixture(t)
			selection := f.selection
			prompt, at := tc.prompt, tc.at
			if prompt == "" {
				prompt = implementerPrompt
			}
			if at.IsZero() {
				at = agentTestAt
			}
			if tc.mutate != nil {
				tc.mutate(t, f, &selection)
			}
			_, err := resolveAgentAdmission(ctx, f.store, selection, f.run.ID, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff, prompt, at)
			if !errors.Is(err, ErrAgentNotAdmissible) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("resolve = %v, want a refusal naming %q", err, tc.want)
			}
			agent, launch := "", (*domain.LaunchSpec)(nil)
			if tc.named {
				agent, launch = agentTestWriterLine, agentTestLaunch(t, f, domain.RoleImplementer)
			} else if tc.check != domain.AdmissionCheckAgentLaunch {
				launch = agentTestLaunch(t, f, domain.RoleImplementer)
			}
			assertUnservedDetail(t, err, tc.check, agent, launch, tc.unserved)
		})
	}
}

func agentTestLaunch(t *testing.T, f *agentAdmissionFixture, role domain.RoleName) *domain.LaunchSpec {
	t.Helper()
	launch, err := f.selection.Launch(role)
	if err != nil {
		t.Fatal(err)
	}
	return &launch
}

func assertAdmissionDetail(
	t *testing.T, err error, check domain.AdmissionCheck, agent string, launch *domain.LaunchSpec,
) {
	t.Helper()
	assertUnservedDetail(t, err, check, agent, launch, nil)
}

func assertUnservedDetail(
	t *testing.T, err error, check domain.AdmissionCheck, agent string, launch *domain.LaunchSpec,
	unserved *domain.AdmissionUnserved,
) {
	t.Helper()
	want := domain.AdmissionRefusal{Check: check, Unserved: unserved}
	if agent != "" {
		want.Agent = &agent
	}
	if launch != nil {
		want.LaunchStage, want.LaunchDigest = &launch.Stage, &launch.Digest
	}
	got := admissionRefusalDetail(err)
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("hold detail of %v = %s, want %s", err, renderDetail(got), renderDetail(&want))
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("hold detail invalid: %v", err)
	}
}

func renderDetail(detail *domain.AdmissionRefusal) string {
	encoded, err := json.Marshal(detail)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

func TestLineupAdmissionRequiresAdapterConformance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	adapters, err := agentbaseline.Adapters()
	if err != nil {
		t.Fatal(err)
	}
	failedAt := agentTestAt
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, adapter := range adapters {
			record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
				AdapterDigest: adapter.Digest, RunnerClass: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformanceFailed, ProvedAt: failedAt,
			})
			if err != nil {
				return err
			}
			if _, err := tx.RecordAdapterConformance(ctx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.recordCatalog(t, f.enrollment.ID, "claude-other-test", "high")
	_, err = resolveAgentAdmission(
		ctx, f.store, f.selection, f.run.ID, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff, agentTestPrompts[domain.RoleImplementer].Digest, agentTestAt,
	)
	if !errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("resolve after a failed conformance pass = %v", err)
	}
	assertAdmissionDetail(t, err, domain.AdmissionCheckAgentLaunchCoverage,
		agentTestWriterLine, agentTestLaunch(t, f, domain.RoleImplementer))
}

func TestLineupAdmissionReChecksTheAdapterProofForTheRunnerClass(t *testing.T) {
	t.Parallel()
	ward, cordoned := domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendCordonedHostProcess
	implementation, specification := domain.StageNameImplementation, domain.StageNameSpecification
	passed, failed := domain.ConformancePassed, domain.ConformanceFailed
	type proof struct {
		class   domain.RunnerBackendClass
		launch  *domain.StageName
		outcome domain.ConformanceOutcome
	}
	wardPass := proof{ward, nil, passed}
	writerPass := proof{cordoned, &implementation, passed}
	for _, tc := range []struct {
		name    string
		proofs  []proof
		class   domain.RunnerBackendClass
		refused bool
	}{
		{name: "cordoned writer on warded coverage alone", proofs: []proof{wardPass}, class: cordoned, refused: true},
		{
			name: "uncordoned writer on warded coverage alone", proofs: []proof{wardPass},
			class: domain.BackendUncordonedSimulatorHostProcess, refused: true,
		},
		{
			name:   "cordoned writer on a cordoned row naming another launch",
			proofs: []proof{wardPass, {cordoned, &specification, passed}}, class: cordoned, refused: true,
		},
		{name: "cordoned writer on a build with no record", class: cordoned, refused: true},
		{name: "warded writer on a build with no record", class: ward, refused: true},
		{
			name:   "cordoned writer after its proof failed",
			proofs: []proof{wardPass, writerPass, {cordoned, &implementation, failed}}, class: cordoned, refused: true,
		},
		{
			name:   "uncordoned writer after the cordoned proof failed",
			proofs: []proof{wardPass, writerPass, {cordoned, &implementation, failed}},
			class:  domain.BackendUncordonedDesktopHostProcess, refused: true,
		},
		{
			name:   "warded writer after the cordoned proof failed",
			proofs: []proof{wardPass, writerPass, {cordoned, &implementation, failed}}, class: ward,
		},
		{name: "cordoned writer on its proved launch", proofs: []proof{wardPass, writerPass}, class: cordoned},
		{
			name: "uncordoned writer on the cordoned writer launch", proofs: []proof{wardPass, writerPass},
			class: domain.BackendUncordonedSimulatorDesktopHostProcess,
		},
		{
			name:   "cordoned writer after a newer warded failure",
			proofs: []proof{writerPass, {ward, nil, failed}}, class: cordoned,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var records []domain.AdapterConformance
			for _, p := range tc.proofs {
				records = append(records, agentTestProof(t, p.class, p.launch, p.outcome))
			}
			f := newAgentAdmissionFixtureProving(t, records...)
			admitted, err := resolveAgentAdmission(t.Context(), f.store, f.selection, f.run.ID, domain.RoleImplementer,
				tc.class, agentTestPrompts[domain.RoleImplementer].Digest, agentTestAt)
			if !tc.refused {
				if err != nil || admitted.binding.AgentDigest == "" {
					t.Fatalf("resolve under %s = %+v, %v; want the writer admitted", tc.class, admitted.binding, err)
				}
				return
			}
			if !errors.Is(err, ErrAgentNotAdmissible) || admitted.binding.AgentDigest != "" {
				t.Fatalf("resolve under %s = %+v, %v; want a refusal", tc.class, admitted.binding, err)
			}
			assertAdmissionDetail(t, err, domain.AdmissionCheckAgentLaunchCoverage,
				agentTestWriterLine, agentTestLaunch(t, f, domain.RoleImplementer))
		})
	}
}

func TestCordonedWriterAdmissionReChecksTheAdapterProofUntilItPasses(t *testing.T) {
	t.Parallel()
	implementation := domain.StageNameImplementation
	base := newAgentAdmissionFixtureProving(t,
		agentTestProof(t, domain.BackendFreshVMReadOnlyVolumeHandoff, nil, domain.ConformancePassed))
	f := inputFilesFixture{agentAdmissionFixture: base, taskID: base.binding.run.TaskID}
	f.composeCordon()
	f.setProjectExecutionMode(new(domain.ExecutionModeCordoned))
	_, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if admitted || !errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("cordoned writer on warded coverage alone = %t, %v; want a refusal", admitted, err)
	}
	if detail := admissionRefusalDetail(err); detail == nil || detail.Check != domain.AdmissionCheckAgentLaunchCoverage {
		t.Fatalf("refusal detail = %s, want %s", renderDetail(detail), domain.AdmissionCheckAgentLaunchCoverage)
	}
	f.setProjectExecutionMode(new(domain.ExecutionModeWard))
	if admission, admitted, err := f.admitAs(t, domain.RoleImplementer); err != nil || !admitted ||
		admission.Backend == string(domain.BackendCordonedHostProcess) {
		t.Fatalf("warded writer without a cordoned proof = %s, %t, %v; want it admitted to the ward",
			admission.Backend, admitted, err)
	}
	f.setProjectExecutionMode(new(domain.ExecutionModeCordoned))
	f.recordProof(t, agentTestProof(t, domain.BackendCordonedHostProcess, &implementation, domain.ConformancePassed))
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted || admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("cordoned writer after its proof passed = %s, %t, %v; want it admitted to the cordon",
			admission.Backend, admitted, err)
	}
}

func TestWithAdmissionRefusesAgentSelectionBesideAnIdentity(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	identity := f.identity.ID
	env := f.engine.admission.environment
	env.AuthIdentityID = &identity
	err := WithAdmission(stageInputBackend{}, []exec.Capability{exec.CapPostExitExport}, env, time.Now)(&Engine{})
	if err == nil || !strings.Contains(err.Error(), "exclusive") {
		t.Fatalf("WithAdmission = %v, want the exclusivity refusal", err)
	}
}

func TestLineupAdmissionGateHoldsEveryAttempt(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	held := errors.New("selection is not active")
	f.engine.admission.environment.Agents.Gate = func(context.Context) error { return held }
	_, _, admitted, err := f.engine.admitAttempt(context.Background(), f.binding, f.stage, f.binding.invocation.ID)
	if admitted || !errors.Is(err, ErrAgentNotAdmissible) || !errors.Is(err, held) {
		t.Fatalf("admitAttempt behind a closed gate = %t, %v", admitted, err)
	}
	if !invocationDispatchHold(err) {
		t.Fatal("a closed gate was not classified as an invocation hold")
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldAdmissionPolicyRefused {
		t.Fatalf("closed gate hold reason = %q, %t", reason, ok)
	}
	assertAdmissionDetail(t, err, domain.AdmissionCheckAgentGate, "", nil)
	if _, err := f.engine.admission.environment.Agents.CheckRole(
		context.Background(), f.store, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff,
		agentTestPrompts[domain.RoleImplementer].Digest, agentTestAt,
	); err != nil {
		t.Fatalf("CheckRole behind a closed gate = %v", err)
	}
}

func TestCutoverLeavesLegacyAdmissionsAndBindsQueuedRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	identity := f.identity.ID
	agents := f.engine.admission.environment.Agents

	queued := domain.Run{
		ID: "run-queued", ProjectID: f.run.ProjectID,
		SpecDigest: f.run.SpecDigest, PolicyDigest: f.run.PolicyDigest,
	}
	queuedStage := domain.Stage{ID: productionStageID(queued.ID), RunID: queued.ID, Name: productionStageName}
	queued.Stages = []domain.Stage{queuedStage}
	queued = seedRunPolicy(t, f.store, queued, nil)

	f.engine.admission.environment.Agents = nil
	f.engine.admission.environment.AuthIdentityID = &identity
	legacy, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted || legacy.AgentBinding != nil {
		t.Fatalf("flag-selected admitAttempt = %t, %v, binding %v", admitted, err, legacy.AgentBinding)
	}
	f.record(t, legacy)

	f.engine.admission.environment.AuthIdentityID = nil
	f.engine.admission.environment.Agents = agents

	var stored domain.ExecutionAdmission
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var found bool
		var err error
		stored, found, err = tx.LookupExecutionAdmission(ctx, legacy.InvocationID)
		if err == nil && !found {
			err = errors.New("the legacy admission is gone")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stored.AgentBinding != nil || stored.AuthIdentityID == nil || *stored.AuthIdentityID != identity {
		t.Fatalf("legacy admission after the cutover = binding %v identity %v", stored.AgentBinding, stored.AuthIdentityID)
	}
	volume, err := f.adapters.Leaser.AuthStoreVolume(ctx, identity, legacy.InvocationID)
	if err != nil || volume != agentTestInterimVolume {
		t.Fatalf("legacy volume after the cutover = %q, %v; want %q", volume, err, agentTestInterimVolume)
	}

	invocation, err := domain.NewAgentInvocation(
		productionInvocationID(queued.ID), []domain.ArtifactID{agentTestInputArtifact}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	admission, _, admitted, err := f.engine.admitAttempt(
		ctx, invocationBinding{run: queued, invocation: invocation}, queuedStage, invocation.ID)
	if err != nil || !admitted || admission.AgentBinding == nil {
		t.Fatalf("queued run admitAttempt = %t, %v", admitted, err)
	}
	if admission.AgentBinding.EnrollmentID != f.enrollment.ID ||
		admission.AgentBinding.LineupRevision != f.selection.LineupRevision {
		t.Fatalf("queued run binding = %+v", *admission.AgentBinding)
	}
	queuedStage.Attempts = []domain.Attempt{{
		ID: admission.AttemptID, StageID: queuedStage.ID, Number: 1, InvocationID: admission.InvocationID,
	}}
	queued.Stages = []domain.Stage{queuedStage}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, queued); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("record the queued run's admission: %v", err)
	}
	volume, err = f.adapters.Leaser.AuthStoreVolume(ctx, identity, admission.InvocationID)
	if err != nil || volume != agentTestGenerationVolume {
		t.Fatalf("queued run volume = %q, %v; want %q", volume, err, agentTestGenerationVolume)
	}
}

func TestLineupAdmissionRefusesAMarkedGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, finding := range domain.AllCredentialIntegrityFindings {
		t.Run(string(finding), func(t *testing.T) {
			f := newAgentAdmissionFixture(t)
			mark := domain.GenerationIntegrityMark{
				EnrollmentID: f.enrollment.ID, Ordinal: f.generation.Ordinal,
				Finding: finding, ObservedAt: agentTestAt.Add(-30 * time.Second),
			}
			if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, err := tx.RecordGenerationIntegrityMark(ctx, mark)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			assertRefusal := func(path string, err error) {
				t.Helper()
				if !errors.Is(err, ErrAgentNotAdmissible) || !errors.Is(err, domain.ErrGenerationIntegrityMarked) {
					t.Fatalf("%s = %v, want %v and %v",
						path, err, ErrAgentNotAdmissible, domain.ErrGenerationIntegrityMarked)
				}
				var marked *domain.GenerationIntegrityMarkedError
				if !errors.As(err, &marked) || marked.Mark != mark {
					t.Fatalf("%s refusal mark = %+v, want %+v", path, marked, mark)
				}
				for _, want := range []string{string(f.enrollment.ID), "generation 1", string(finding)} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("%s refusal %q does not name %q", path, err, want)
					}
				}
			}
			_, err := ResolveRole(ctx, f.store, f.selection.Tree, domain.RoleImplementer)
			assertRefusal("ResolveRole", err)
			_, err = f.selection.CheckRole(ctx, f.store, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff,
				agentTestPrompts[domain.RoleImplementer].Digest, agentTestAt)
			assertRefusal("CheckRole", err)
			_, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
			if admitted {
				t.Fatal("an attempt was admitted on a marked generation")
			}
			assertRefusal("admitAttempt", err)
			assertAdmissionDetail(t, err, domain.AdmissionCheckGenerationIntegrityMarked,
				"", agentTestLaunch(t, f, domain.RoleImplementer))

			var next domain.EnrollmentGeneration
			if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if err := tx.ReleaseAuthStoreMutationLease(
					ctx, f.identity.ID, "inv-adopt", f.generation.LeaseFence, agentTestAt.Add(-25*time.Second)); err != nil {
					return err
				}
				lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, f.identity.ID, "inv-reenroll",
					&domain.LeaseGenerationBinding{
						EnrollmentID: f.enrollment.ID, Generation: f.generation.Ordinal,
						AuthStoreVolume:     agentTestGenerationVolume,
						StoreManifestDigest: f.generation.StoreManifestDigest,
					}, agentTestAt.Add(-20*time.Second), agentTestAt.Add(10*time.Minute))
				if err != nil {
					return err
				}
				next, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
					EnrollmentID: f.enrollment.ID, AuthStoreVolume: agentTestGenerationVolume,
					StoreManifestDigest: f.generation.StoreManifestDigest, LeaseFence: lease.Fence,
					AccountBinding: f.identity.AccountBinding, RecordedAt: agentTestAt.Add(-10 * time.Second),
				}, agentTestAt.Add(-10*time.Second))
				return err
			}); err != nil {
				t.Fatalf("re-enroll: %v", err)
			}
			if _, err := ResolveRole(ctx, f.store, f.selection.Tree, domain.RoleImplementer); err != nil {
				t.Fatalf("ResolveRole after re-enrollment: %v", err)
			}
			admission, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
			if err != nil || !admitted {
				t.Fatalf("admitAttempt after re-enrollment = %t, %v", admitted, err)
			}
			if admission.AgentBinding == nil || admission.AgentBinding.EnrollmentGeneration != next.Ordinal ||
				next.Ordinal != f.generation.Ordinal+1 {
				t.Fatalf("admitted binding = %+v, want generation %d", admission.AgentBinding, f.generation.Ordinal+1)
			}
			f.record(t, admission)
			err = f.store.Read(ctx, func(tx *store.ReadTx) error {
				return tx.RequireGenerationUnmarked(ctx, f.enrollment.ID, f.generation.Ordinal)
			})
			var marked *domain.GenerationIntegrityMarkedError
			if !errors.As(err, &marked) || marked.Mark != mark {
				t.Fatalf("generation 1 after re-enrollment = %v, want mark %+v", err, mark)
			}
		})
	}
}

func TestReviewCheckRefusesAMarkedGenerationAfterOtherChecks(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	ctx := t.Context()
	prompts := make(map[domain.RoleName]agentbaseline.Prompt)
	for role, prompt := range agentTestPrompts {
		prompts[role] = prompt
	}
	prompts[domain.RoleReviewer] = agentbaseline.Prompt{Name: "review", Digest: agentTestDigest("6")}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: f.enrollment, ClaudeReviewEnrollment: &f.enrollment,
		Writers: agentTestWriters(), ReviewModel: "claude-review-test", ReviewEffort: domain.EffortHigh,
		TermsBasisDate: "2026-08-01", Prompts: prompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := ReviewRole{
		Role: domain.RoleReviewer, PromptName: "review", PromptDigest: agentTestDigest("6"),
		HarnessClient: domain.HarnessClientClaudeCode, Vendor: domain.AgentVendorClaude,
	}
	check := func(spec ReviewRole, launch func(domain.RoleName) (domain.LaunchSpec, error), at time.Time) (ReviewRoleAgent, error) {
		return CheckReviewRole(ctx, f.store, tree, launch, spec, "", at)
	}
	want, err := check(spec, agentbaseline.RoleLaunch, agentTestAt)
	if err != nil {
		t.Fatal(err)
	}
	mark := domain.GenerationIntegrityMark{
		EnrollmentID: f.enrollment.ID, Ordinal: f.generation.Ordinal,
		Finding: domain.CredentialIntegrityCorruption, ObservedAt: agentTestAt,
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordGenerationIntegrityMark(ctx, mark)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err := check(spec, agentbaseline.RoleLaunch, agentTestAt)
	var marked *domain.GenerationIntegrityMarkedError
	if !errors.Is(err, ErrAgentNotAdmissible) || !errors.Is(err, domain.ErrGenerationIntegrityMarked) ||
		!errors.As(err, &marked) || marked.Mark != mark || !reflect.DeepEqual(got, want) {
		t.Fatalf("marked review check = %+v, %v; want checked agent and typed mark", got, err)
	}
	badPrompt := spec
	badPrompt.PromptDigest = agentTestDigest("9")
	otherClient := spec
	otherClient.HarnessClient = domain.HarnessClientCodexCLI
	for name, tc := range map[string]struct {
		spec   ReviewRole
		launch func(domain.RoleName) (domain.LaunchSpec, error)
		at     time.Time
		want   string
	}{
		"prompt": {badPrompt, agentbaseline.RoleLaunch, agentTestAt, "this daemon reviews with"},
		"client": {otherClient, agentbaseline.RoleLaunch, agentTestAt, "runs harness client"},
		"launch": {spec, func(domain.RoleName) (domain.LaunchSpec, error) {
			return domain.LaunchSpec{}, errors.New("launch unavailable")
		}, agentTestAt, "launch unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := check(tc.spec, tc.launch, tc.at)
			if !errors.Is(err, ErrAgentNotAdmissible) || errors.Is(err, domain.ErrGenerationIntegrityMarked) ||
				!strings.Contains(err.Error(), tc.want) || !reflect.DeepEqual(got, ReviewRoleAgent{}) {
				t.Fatalf("mark plus %s failure = %+v, %v", name, got, err)
			}
		})
	}
}

func TestMarkAfterResolutionHoldsTheInvocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	admission, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted {
		t.Fatalf("admitAttempt = %t, %v", admitted, err)
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordGenerationIntegrityMark(ctx, domain.GenerationIntegrityMark{
			EnrollmentID: f.enrollment.ID, Ordinal: f.generation.Ordinal,
			Finding: domain.CredentialIntegrityCorruption, ObservedAt: agentTestAt,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	run, stage := f.run, f.stage
	stage.Attempts = []domain.Attempt{{
		ID: admission.AttemptID, StageID: stage.ID, Number: 1, InvocationID: admission.InvocationID,
	}}
	run.Stages = []domain.Stage{stage}
	err = f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, admission)
	})
	if !errors.Is(err, domain.ErrGenerationIntegrityMarked) || errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("record after the mark = %v, want the store's %v alone", err, domain.ErrGenerationIntegrityMarked)
	}
	if !invocationDispatchHold(err) {
		t.Fatal("the store's marked-generation refusal does not hold the invocation")
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldAdmissionPolicyRefused {
		t.Fatalf("hold reason = %q, %t, want %q", reason, ok, domain.HoldAdmissionPolicyRefused)
	}
}

func (f *agentAdmissionFixture) lineSelection(t *testing.T, name string) *domain.TaskLineSelection {
	t.Helper()
	selection, ok := f.names[name]
	if !ok {
		t.Fatalf("the fixture names no selection %s", name)
	}
	return &selection
}

func (f *agentAdmissionFixture) lineAgent(line domain.TaskLine) string {
	if line.Selection == nil {
		return ""
	}
	found := ""
	for name, selection := range f.names {
		if selection == *line.Selection {
			if found != "" {
				return ""
			}
			found = name
		}
	}
	return found
}

func TestResolveNamesKeepsTheEnrollmentAcrossARouteTermsEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	edited, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: f.enrollment, Writers: agentTestWriters(), TermsBasisDate: "2026-09-01",
		Prompts: agentTestPrompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	name := agentTestWriterAgent
	names := f.lineSelection(t, name).Names()
	var before, after RoleAgent
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if before, err = resolveNames(ctx, tx, f.selection.Tree, names, &name); err != nil {
			return err
		}
		after, err = resolveNames(ctx, tx, edited, names, &name)
		return err
	}); err != nil {
		t.Fatalf("resolve across a terms edit: %v", err)
	}
	if before.Route.Digest == after.Route.Digest || after.Route.TermsBasisDate != "2026-09-01" {
		t.Fatalf("route digests %s and %s, terms %q, want the edited route", before.Route.Digest,
			after.Route.Digest, after.Route.TermsBasisDate)
	}
	if !reflect.DeepEqual(after.Enrollment, f.enrollment) || !reflect.DeepEqual(before.Enrollment, after.Enrollment) {
		t.Fatalf("enrollment after the edit = %+v, want %+v unchanged", after.Enrollment, f.enrollment)
	}
}
