package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	antigravityWriterModel      = "gemini-3.6-flash-high"
	antigravityWriterEnrollment = "google-main/antigravity_cli"
	antigravityWriterRoute      = "google-antigravity"
)

var antigravityWriterEgress = []string{
	"daily-cloudcode-pa.googleapis.com:443", "oauth2.googleapis.com:443", "www.googleapis.com:443",
}

func antigravityWriterAdapter(t *testing.T) domain.AdapterFragment {
	t.Helper()
	adapter, err := agentbaseline.AntigravityImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func antigravityWriterProof(
	t *testing.T, adapter domain.AdapterFragment, launch domain.StageName, outcome domain.ConformanceOutcome,
) domain.AdapterConformance {
	t.Helper()
	return codexWriterProof(
		t, adapter.Digest, domain.BackendCordonedHostProcess, &launch, outcome, adapter.LaunchCapabilities)
}

func antigravityWriterPass(t *testing.T) domain.AdapterConformance {
	t.Helper()
	return antigravityWriterProof(t, antigravityWriterAdapter(t), domain.StageNameImplementation, domain.ConformancePassed)
}

func newAntigravityWriterFixture(
	t *testing.T, names domain.AgentSelectionNames, proofs ...domain.AdapterConformance,
) inputFilesFixture {
	t.Helper()
	f := newAgentAdmissionFixtureProving(t, proofs...)
	f.identity = domain.AuthIdentity{
		ID: "google-main", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-fixture-0003",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
	}
	f.enrollment = domain.ClientEnrollment{
		ID: antigravityWriterEnrollment, AuthIdentityID: f.identity.ID,
		HarnessClient: domain.HarnessClientAntigravityCLI, Route: antigravityWriterRoute,
		AuthMethod: domain.AuthMethodCLIHeld, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, AccountBinding: f.identity.AccountBinding,
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(t.Context(), f.identity, agentTestAt.Add(-4*time.Minute)); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(t.Context(), f.enrollment, agentTestAt.Add(-3*time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	route := domain.RouteFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion, ServiceOperator: "google", Protocol: "cloudcode",
		InferenceAuthorities: antigravityWriterEgress, BillingMode: "subscription", FallbackPolicy: "fail_closed",
		TermsBasisDate: "2026-08-01",
	}
	var err error
	if route.Digest, err = route.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	tree := f.selection.Tree
	tree.Routes = append(slices.Clone(tree.Routes), agenttree.Route{Name: antigravityWriterRoute, Fragment: route})
	adapter := antigravityWriterAdapter(t)
	tree.Adapters = append(slices.Clone(tree.Adapters),
		agenttree.Adapter{Name: adapter.AdapterBuild, Fragment: adapter})
	tree.Lineup = slices.Clone(tree.Lineup)
	for i := range tree.Lineup {
		if tree.Lineup[i].Key == string(domain.RoleImplementer) {
			names.Enrollment = antigravityWriterEnrollment
			tree.Lineup[i].Selection.Names = names
		}
	}
	f.setTree(t, tree)
	f.selection.VendorEffectiveEgress = map[domain.AgentVendor][]string{
		domain.AgentVendorClaude:      {"api.anthropic.com:443"},
		domain.AgentVendorAntigravity: antigravityWriterEgress,
	}
	instructions := filepath.Join(t.TempDir(), "instructions.md")
	if err := os.WriteFile(instructions, []byte("operator instructions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	selection := f.selection
	f.engine.admission.environment.Agents = &selection
	f.engine.admission.environment.VendorInstructionsFor = map[domain.AgentVendor]VendorInstructionConfig{
		domain.AgentVendorAntigravity: {
			Vendor: domain.AgentVendorAntigravity, Delivery: domain.VendorInstructionDeliveryACPPrompt,
			HostPath: instructions,
		},
	}
	return inputFilesFixture{agentAdmissionFixture: f, taskID: f.binding.run.TaskID}
}

var antigravityWriterNames = domain.AgentSelectionNames{Model: antigravityWriterModel, Effort: "high"}

func (f inputFilesFixture) signInAntigravity(
	t *testing.T, host domain.ExecutionHostID, at time.Time, kinds ...domain.AntigravityCallKind,
) domain.EnrollmentGeneration {
	t.Helper()
	return storetest.SignInAntigravity(t, f.store, antigravityWriterEnrollment, host, "agy-home-"+string(host), at, kinds...)
}

func (f inputFilesFixture) resolveAntigravity(
	t *testing.T, role domain.RoleName, class domain.RunnerBackendClass, host domain.ExecutionHostID,
) (agentAdmission, error) {
	t.Helper()
	return resolveAgentAdmissionOn(t.Context(), f.store, f.selection, f.run.ID, role, class,
		agentTestPrompts[role].Digest, agentTestAt, host)
}

func TestAntigravityImplementerAdmitsOnTheCordonAndBindsItsSignIn(t *testing.T) {
	t.Parallel()
	f := newAntigravityWriterFixture(t, antigravityWriterNames, antigravityWriterPass(t))
	generation := f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute), domain.AntigravityCallWriter)
	f.composeCordon()
	f.setProjectExecutionMode(new(domain.ExecutionModeCordoned))
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admitAs = %t, %v; want the Antigravity implementer admitted", admitted, err)
	}
	binding := admission.AgentBinding
	if admission.Backend != string(domain.BackendCordonedHostProcess) || binding == nil ||
		binding.HarnessClient != domain.HarnessClientAntigravityCLI || binding.RouteModelID != antigravityWriterModel ||
		binding.NativeEffort != "high" || binding.LineageGroup != domain.LineageGroupGoogle ||
		binding.EnrollmentGeneration != generation.Ordinal || binding.StoreManifestDigest != nil ||
		!slices.Equal(binding.EffectiveEgress, antigravityWriterEgress) {
		t.Fatalf("admission backend %q binding %+v", admission.Backend, binding)
	}
	instructions := admission.StageInputs.VendorInstructions
	if instructions == nil || instructions.Vendor != domain.AgentVendorAntigravity ||
		instructions.Delivery != domain.VendorInstructionDeliveryACPPrompt || instructions.Digest == nil {
		t.Fatalf("vendor instructions = %+v, want the operator's, delivered in the ACP prompt", instructions)
	}
	f.record(t, admission)
}

func TestAntigravityImplementerIsAdmittedOnAnotherHostUnderThatHostsOwnSignIn(t *testing.T) {
	t.Parallel()
	f := newAntigravityWriterFixture(t, antigravityWriterNames, antigravityWriterPass(t))
	cordoned := domain.BackendCordonedHostProcess
	const mini, idle domain.ExecutionHostID = "named-mini", "named-idle"
	addRunnerHost(t, f.store, mini)
	addRunnerHost(t, f.store, idle)
	f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-2*time.Minute), domain.AntigravityCallReview)
	generation := f.signInAntigravity(t, mini, agentTestAt.Add(-time.Minute), domain.AntigravityCallWriter)
	admitted, err := f.resolveAntigravity(t, domain.RoleImplementer, cordoned, mini)
	if err != nil || admitted.binding.EnrollmentGeneration != generation.Ordinal {
		t.Fatalf("resolve on the approved host = generation %d, %v; want %d",
			admitted.binding.EnrollmentGeneration, err, generation.Ordinal)
	}
	open, closed, err := signedInHosts([]hostAdmission{{host: domain.DaemonHostID}, {host: mini}, {host: idle}}, nil,
		func(host domain.ExecutionHostID) (agentAdmission, error) {
			return f.resolveAntigravity(t, domain.RoleImplementer, cordoned, host)
		})
	if err != nil || len(open) != 1 || open[0].host != mini || len(closed) != 2 {
		t.Fatalf("offered %v, closed %v, %v; want only the host approved for a writer", open, closed, err)
	}
}

func TestAntigravityImplementerNeedsAWriterApprovalOnItsCurrentSignIn(t *testing.T) {
	t.Parallel()
	cordoned := domain.BackendCordonedHostProcess
	notWriter := slices.DeleteFunc(slices.Clone(domain.AllAntigravityCallKinds), func(kind domain.AntigravityCallKind) bool {
		return kind == domain.AntigravityCallWriter
	})
	for name, arrange := range map[string]func(*testing.T, inputFilesFixture){
		"never signed in": func(*testing.T, inputFilesFixture) {},
		"no approval": func(t *testing.T, f inputFilesFixture) {
			f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute))
		},
		"every other call approved": func(t *testing.T, f inputFilesFixture) {
			f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute), notWriter...)
		},
		"an approval of an earlier sign-in": func(t *testing.T, f inputFilesFixture) {
			f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Hour), domain.AntigravityCallWriter)
			f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute), domain.AntigravityCallReview)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAntigravityWriterFixture(t, antigravityWriterNames, antigravityWriterPass(t))
			arrange(t, f)
			_, err := f.resolveAntigravity(t, domain.RoleImplementer, cordoned, domain.DaemonHostID)
			if !errors.Is(err, domain.ErrNoAntigravitySignIn) || !errors.Is(err, ErrAgentNotAdmissible) {
				t.Fatalf("resolve = %v, want %v", err, domain.ErrNoAntigravitySignIn)
			}
		})
	}
}

func TestAntigravityImplementerNeedsAPassingWriterProof(t *testing.T) {
	t.Parallel()
	review, err := agentbaseline.AntigravityReviewAdapter()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		proofs func(*testing.T) []domain.AdapterConformance
		want   string
	}{
		"none": {func(*testing.T) []domain.AdapterConformance { return nil }, "has no conformance record"},
		"the review proof alone": {func(t *testing.T) []domain.AdapterConformance {
			return []domain.AdapterConformance{
				antigravityWriterProof(t, review, domain.StageNameReview, domain.ConformancePassed),
			}
		}, "has no conformance record"},
		"a later failure": {func(t *testing.T) []domain.AdapterConformance {
			failed := antigravityWriterProof(t, antigravityWriterAdapter(t), domain.StageNameImplementation, domain.ConformanceFailed)
			failed.ProvedAt = agentTestAt.Add(-30 * time.Second)
			return []domain.AdapterConformance{antigravityWriterPass(t), failed}
		}, `records outcome "failed"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAntigravityWriterFixture(t, antigravityWriterNames, tc.proofs(t)...)
			f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute), domain.AntigravityCallWriter)
			_, err := f.resolveAntigravity(
				t, domain.RoleImplementer, domain.BackendCordonedHostProcess, domain.DaemonHostID)
			assertCodexRefusal(t, err, domain.AdmissionCheckAgentLaunchCoverage, tc.want)
		})
	}
}

func TestAntigravityImplementerRefusesANonGoogleModelItsCatalogLists(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		names  domain.AgentSelectionNames
		listed string
		want   string
	}{
		"a Claude model": {domain.AgentSelectionNames{Model: "claude-opus-4-6-high", Effort: "high"}, "high", "is not a Google model"},
		"a model whose id names another effort": {
			domain.AgentSelectionNames{Model: "gemini-3.6-flash-low", Effort: "high"}, "high", "runs at effort low",
		},
		"an effort the catalog lacks": {antigravityWriterNames, "low", "high"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAntigravityWriterFixture(t, tc.names, antigravityWriterPass(t))
			f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute), domain.AntigravityCallWriter)
			f.recordCatalog(t, antigravityWriterEnrollment, tc.names.Model, tc.listed)
			_, err := f.resolveAntigravity(
				t, domain.RoleImplementer, domain.BackendCordonedHostProcess, domain.DaemonHostID)
			assertCodexRefusal(t, err, domain.AdmissionCheckAgentResolution, tc.want)
		})
	}
}

func TestAntigravityWriterJoinRefusesEverythingButThePinnedImplementer(t *testing.T) {
	t.Parallel()
	f := newAntigravityWriterFixture(t, antigravityWriterNames, antigravityWriterPass(t))
	f.signInAntigravity(t, domain.DaemonHostID, agentTestAt.Add(-time.Minute), domain.AntigravityCallWriter)
	valid, err := ResolveRole(t.Context(), f.store, f.selection.Tree, domain.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	launch := *agentTestLaunch(t, f.agentAdmissionFixture, domain.RoleImplementer)
	type join struct {
		role    domain.RoleName
		agent   RoleAgent
		adapter domain.AdapterFragment
		class   domain.RunnerBackendClass
	}
	pinned := func() join {
		return join{domain.RoleImplementer, valid, antigravityWriterAdapter(t), domain.BackendCordonedHostProcess}
	}
	check := func(j join) (domain.AdmissionCheck, error) {
		return checkAntigravityWriterJoin(j.role, j.agent, j.adapter, launch, j.class)
	}
	if refused, err := check(pinned()); err != nil {
		t.Fatalf("the pinned implementer = %s, %v; want it joined", refused, err)
	}
	coverage, resolution := domain.AdmissionCheckAgentLaunchCoverage, domain.AdmissionCheckAgentResolution
	for name, tc := range map[string]struct {
		mutate func(*join)
		check  domain.AdmissionCheck
		want   string
	}{
		"the specifier":  {func(j *join) { j.role = domain.RoleSpecifier }, domain.AdmissionCheckAgentRole, "runs the implementer role"},
		"the remediator": {func(j *join) { j.role = domain.RoleRemediator }, domain.AdmissionCheckAgentRole, "runs the implementer role"},
		"the review adapter": {func(j *join) {
			review, err := agentbaseline.AntigravityReviewAdapter()
			if err != nil {
				t.Fatal(err)
			}
			j.adapter = review
		}, coverage, "is not the pinned"},
		"the ward":             {func(j *join) { j.class = domain.BackendFreshVMReadOnlyVolumeHandoff }, coverage, "runs only under"},
		"an uncordoned run":    {func(j *join) { j.class = domain.BackendUncordonedSimulatorHostProcess }, coverage, "runs only under"},
		"another provider":     {func(j *join) { j.agent.Identity.Provider = domain.AuthProviderOpenAI }, resolution, "not a Google one"},
		"a login Freeside has": {func(j *join) { j.agent.Enrollment.AuthMethod = domain.AuthMethodOAuth }, resolution, "not a sign-in the CLI holds"},
		"an API key": {func(j *join) {
			j.agent.Enrollment.CredentialMode = domain.CredentialAPIKeyIsolated
		}, resolution, "not a contained subscription"},
		"another operator's route": {func(j *join) { j.agent.Route.ServiceOperator = "anthropic" }, resolution, "not a Google subscription route"},
		"a metered route":          {func(j *join) { j.agent.Route.BillingMode = "metered" }, resolution, "not a Google subscription route"},
		"a route that falls back":  {func(j *join) { j.agent.Route.FallbackPolicy = "next_provider" }, resolution, "fails closed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := pinned()
			tc.mutate(&j)
			refused, err := check(j)
			if !errors.Is(err, errAntigravityWriterRefused) || !strings.Contains(err.Error(), tc.want) || refused != tc.check {
				t.Fatalf("join = %s, %v; want a %s refusal naming %q", refused, err, tc.check, tc.want)
			}
		})
	}
}
