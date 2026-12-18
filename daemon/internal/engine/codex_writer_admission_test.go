package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	codexWriterModel      = "gpt-5.6-sol"
	codexWriterEnrollment = "codex-main/codex_cli"
	codexWriterLine       = codexWriterEnrollment + "/" + codexWriterModel + "/high"
	codexWriterVolume     = "codex-generation"
)

var codexWriterEgress = []string{"chatgpt.com:443"}

func codexWriterCapabilities() domain.LaunchCapabilitySet {
	return domain.NewLaunchCapabilitySet(
		domain.LaunchCapMutationTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
		domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract)
}

func codexWriterProof(
	t *testing.T, adapter domain.Digest, class domain.RunnerBackendClass, launch *domain.StageName,
	outcome domain.ConformanceOutcome, capabilities domain.LaunchCapabilitySet,
) domain.AdapterConformance {
	t.Helper()
	input := domain.AdapterConformanceInput{
		AdapterDigest: adapter, RunnerClass: class, Launch: launch, Outcome: outcome,
		ProvedAt: agentTestAt.Add(-time.Minute),
	}
	if outcome == domain.ConformancePassed {
		input.ProvedCapabilities = domain.LaunchCapabilitiesProvableUnder(class, capabilities)
	}
	record, err := domain.NewAdapterConformance(input)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func codexWriterDigest(t *testing.T) domain.Digest {
	t.Helper()
	adapter, err := agentbaseline.CodexImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	return adapter.Digest
}

func codexWriterPass(t *testing.T) domain.AdapterConformance {
	t.Helper()
	implementation := domain.StageNameImplementation
	return codexWriterProof(t, codexWriterDigest(t), domain.BackendCordonedHostProcess, &implementation,
		domain.ConformancePassed, codexWriterCapabilities())
}

func newCodexWriterFixture(
	t *testing.T, tokenExpiry time.Time, proofs ...domain.AdapterConformance,
) inputFilesFixture {
	t.Helper()
	ctx := context.Background()
	f := newAgentAdmissionFixtureProving(t, proofs...)
	f.identity = domain.AuthIdentity{
		ID: "codex-main", Provider: domain.AuthProviderOpenAI, AccountBinding: "acct-fixture-0002",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "codex-interim", RefreshStrategy: domain.RefreshOnDemand},
	}
	f.enrollment = domain.ClientEnrollment{
		ID: codexWriterEnrollment, AuthIdentityID: f.identity.ID,
		HarnessClient: domain.HarnessClientCodexCLI, Route: agentbaseline.DefaultCodexRoute,
		AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: f.identity.AccountBinding,
	}
	manifest := agentTestDigest("a")
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, f.identity, agentTestAt.Add(-4*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, f.enrollment, agentTestAt.Add(-3*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, f.identity.ID, "inv-adopt-codex",
			&domain.LeaseGenerationBinding{
				EnrollmentID: f.enrollment.ID, Generation: 0,
				AuthStoreVolume: codexWriterVolume, StoreManifestDigest: new(manifest),
			}, agentTestAt.Add(-2*time.Minute), agentTestAt.Add(10*time.Minute))
		if err != nil {
			return err
		}
		f.generation, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: f.enrollment.ID, AuthStoreVolume: codexWriterVolume,
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence, TokenExpiry: new(tokenExpiry),
			AccountBinding: f.identity.AccountBinding, RecordedAt: agentTestAt.Add(-time.Minute),
		}, agentTestAt.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	claude, err := readEnrollment(ctx, f.store, agentTestEnrollment)
	if err != nil {
		t.Fatal(err)
	}
	writers := agentTestWriters()
	writers[domain.RoleImplementer] = agentbaseline.Selection{Model: codexWriterModel, Effort: domain.EffortHigh}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: claude, CodexImplementer: &f.enrollment, Writers: writers,
		TermsBasisDate: "2026-08-01", Prompts: agentTestPrompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.setTree(t, tree)
	f.selection.EffectiveEgress = slices.Clone(codexWriterEgress)
	selection := f.selection
	f.engine.admission.environment.Agents = &selection
	f.engine.admission.environment.VendorInstructions.Vendor = domain.AgentVendorCodex
	return inputFilesFixture{agentAdmissionFixture: f, taskID: f.binding.run.TaskID}
}

func readEnrollment(
	ctx context.Context, st *store.Store, id domain.ClientEnrollmentID,
) (domain.ClientEnrollment, error) {
	var enrollment domain.ClientEnrollment
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		enrollment, err = tx.GetClientEnrollment(ctx, id)
		return err
	})
	return enrollment, err
}

func (f *agentAdmissionFixture) setTree(t *testing.T, tree agenttree.Tree) {
	t.Helper()
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if f.selection.LineupRevision, err = agenttree.Revision(files); err != nil {
		t.Fatal(err)
	}
	if f.selection.Tree, err = agenttree.Parse(files); err != nil {
		t.Fatal(err)
	}
}

func (f inputFilesFixture) resolveCodex(
	t *testing.T, role domain.RoleName, class domain.RunnerBackendClass,
) (agentAdmission, error) {
	t.Helper()
	return resolveAgentAdmission(t.Context(), f.store, f.selection, f.run.ID, role, class,
		agentTestPrompts[role].Digest, agentTestAt)
}

func assertCodexRefusal(t *testing.T, err error, check domain.AdmissionCheck, want string) {
	t.Helper()
	if !errors.Is(err, ErrAgentNotAdmissible) || !strings.Contains(err.Error(), want) {
		t.Fatalf("resolve = %v, want a refusal naming %q", err, want)
	}
	if detail := admissionRefusalDetail(err); detail == nil || detail.Check != check {
		t.Fatalf("refusal detail = %s, want %s", renderDetail(detail), check)
	}
}

func TestCodexImplementerAdmitsOnTheCordonAndBindsItsSnapshot(t *testing.T) {
	t.Parallel()
	f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterPass(t))
	f.composeCordon()
	f.setProjectExecutionMode(new(domain.ExecutionModeCordoned))
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admitAs = %t, %v; want the Codex implementer admitted", admitted, err)
	}
	if admission.Backend != string(domain.BackendCordonedHostProcess) ||
		admission.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("admission backend %q host %v, want the daemon host's cordon", admission.Backend, admission.ExecutionHostID)
	}
	launch := agentTestLaunch(t, f.agentAdmissionFixture, domain.RoleImplementer)
	binding := admission.AgentBinding
	if binding == nil || !binding.SelectionAdmitted() ||
		binding.HarnessClient != domain.HarnessClientCodexCLI ||
		binding.SelectionModelID != codexWriterModel || binding.SelectionEffort != string(domain.EffortHigh) ||
		binding.RouteModelID != codexWriterModel || binding.NativeEffort != string(domain.EffortHigh) ||
		binding.LaunchDigest != launch.Digest || binding.LineupRevision != f.selection.LineupRevision ||
		binding.EnrollmentID != f.enrollment.ID || binding.EnrollmentGeneration != f.generation.Ordinal ||
		binding.StoreManifestDigest == nil || *binding.StoreManifestDigest != *f.generation.StoreManifestDigest ||
		binding.LineageGroup != domain.LineageGroupOpenAI ||
		!slices.Equal(binding.EffectiveEgress, codexWriterEgress) {
		t.Fatalf("agent binding = %+v", binding)
	}
	if admission.AuthIdentityID == nil || *admission.AuthIdentityID != f.identity.ID ||
		admission.CredentialMode != domain.CredentialSubscriptionContained {
		t.Fatalf("admitted identity %v mode %q, want the Codex enrollment's", admission.AuthIdentityID, admission.CredentialMode)
	}
	f.record(t, admission)
}

func TestCodexImplementerRunsOnlyOnTheCordon(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			ward := codexWriterProof(t, codexWriterDigest(t), domain.BackendFreshVMReadOnlyVolumeHandoff, nil,
				domain.ConformancePassed, codexWriterCapabilities())
			f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterPass(t), ward)
			_, err := f.resolveCodex(t, domain.RoleImplementer, class)
			assertCodexRefusal(t, err, domain.AdmissionCheckAgentLaunchCoverage, "runs only under")
		})
	}
}

func TestCodexImplementerNeedsAPassingProofOfItsPinnedAdapter(t *testing.T) {
	t.Parallel()
	implementation, specification, review :=
		domain.StageNameImplementation, domain.StageNameSpecification, domain.StageNameReview
	cordoned := domain.BackendCordonedHostProcess
	for _, tc := range []struct {
		name   string
		proofs func(t *testing.T) []domain.AdapterConformance
		want   string
	}{
		{
			name:   "registration alone",
			proofs: func(*testing.T) []domain.AdapterConformance { return nil },
			want:   "has no conformance record",
		},
		{
			name: "the latest proof failed",
			proofs: func(t *testing.T) []domain.AdapterConformance {
				failed := codexWriterProof(t, codexWriterDigest(t), cordoned, &implementation,
					domain.ConformanceFailed, nil)
				failed.ProvedAt = agentTestAt.Add(-30 * time.Second)
				return []domain.AdapterConformance{codexWriterPass(t), failed}
			},
			want: `records outcome "failed"`,
		},
		{
			name: "a proof of the specification launch",
			proofs: func(t *testing.T) []domain.AdapterConformance {
				return []domain.AdapterConformance{codexWriterProof(t, codexWriterDigest(t), cordoned, &specification,
					domain.ConformancePassed, codexWriterCapabilities())}
			},
			want: "has no conformance record",
		},
		{
			name: "a proof of the Codex review adapter",
			proofs: func(t *testing.T) []domain.AdapterConformance {
				reviewer, err := agentbaseline.CodexReviewAdapter()
				if err != nil {
					t.Fatal(err)
				}
				return []domain.AdapterConformance{codexWriterProof(t, reviewer.Digest, cordoned, &review,
					domain.ConformancePassed, reviewer.LaunchCapabilities)}
			},
			want: "has no conformance record",
		},
		{
			name: "a proof of another build",
			proofs: func(t *testing.T) []domain.AdapterConformance {
				return []domain.AdapterConformance{
					agentTestProof(t, cordoned, &implementation, domain.ConformancePassed),
				}
			},
			want: "has no conformance record",
		},
		{
			name: "a proof without mutation tools",
			proofs: func(t *testing.T) []domain.AdapterConformance {
				return []domain.AdapterConformance{codexWriterProof(t, codexWriterDigest(t), cordoned, &implementation,
					domain.ConformancePassed, domain.NewLaunchCapabilitySet(
						domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput,
						domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract))}
			},
			want: string(domain.LaunchCapMutationTools),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), tc.proofs(t)...)
			_, err := f.resolveCodex(t, domain.RoleImplementer, cordoned)
			assertCodexRefusal(t, err, domain.AdmissionCheckAgentLaunchCoverage, tc.want)
		})
	}
}

func TestCodexImplementerRefusesAnAdapterOtherThanThePin(t *testing.T) {
	t.Parallel()
	implementation := domain.StageNameImplementation
	pinned, err := agentbaseline.CodexImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	changed := pinned
	changed.SendableEfforts = []domain.EffortLevel{domain.EffortHigh}
	if changed.Digest, err = changed.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterProof(t, changed.Digest,
		domain.BackendCordonedHostProcess, &implementation, domain.ConformancePassed, codexWriterCapabilities()))
	tree := f.selection.Tree
	tree.Adapters = slices.Clone(tree.Adapters)
	for i, adapter := range tree.Adapters {
		if adapter.Name == agentbaseline.CodexImplementationAdapterName {
			tree.Adapters[i].Fragment = changed
		}
	}
	f.setTree(t, tree)
	_, err = f.resolveCodex(t, domain.RoleImplementer, domain.BackendCordonedHostProcess)
	assertCodexRefusal(t, err, domain.AdmissionCheckAgentLaunchCoverage, "is not the pinned Codex implementation adapter")
}

func TestCodexWriterRunsOnlyTheImplementerRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterPass(t))
	implementer, err := lineupLine(f.selection.Tree, domain.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	codex := implementer.TaskLineSelection()
	if err := CheckTaskLineSelection(ctx, f.store, f.selection.Tree, f.selection.Launch,
		domain.RoleImplementer, codex); err != nil {
		t.Fatalf("task line on the implementer = %v, want it accepted", err)
	}
	for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleRemediator} {
		t.Run(string(role), func(t *testing.T) {
			if err := CheckTaskLineSelection(ctx, f.store, f.selection.Tree, f.selection.Launch,
				role, codex); !errors.Is(err, errCodexWriterRefused) {
				t.Fatalf("task line on the %s = %v, want the Codex writer refusal", role, err)
			}
			moved := f.clone()
			tree := moved.selection.Tree
			tree.Lineup = slices.Clone(tree.Lineup)
			for i := range tree.Lineup {
				if tree.Lineup[i].Key == string(role) {
					tree.Lineup[i].Selection.Names = implementer.Names
				}
			}
			moved.selection.Tree = tree
			_, err := moved.resolveCodex(t, role, domain.BackendCordonedHostProcess)
			assertCodexRefusal(t, err, domain.AdmissionCheckAgentRole, "runs the implementer role")
		})
	}
}

func (f inputFilesFixture) clone() inputFilesFixture {
	copied := *f.agentAdmissionFixture
	return inputFilesFixture{agentAdmissionFixture: &copied, taskID: f.taskID}
}

func TestCodexWriterRefusesAnUnfitCredentialOrRoute(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterPass(t))
	agent, err := ResolveRole(ctx, f.store, f.selection.Tree, domain.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := agentbaseline.CodexImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	launch := *agentTestLaunch(t, f.agentAdmissionFixture, domain.RoleImplementer)
	if check, err := checkCodexWriterJoin(domain.RoleImplementer, agent, pinned, launch); err != nil {
		t.Fatalf("the fixture's Codex writer = %s, %v; want it joined", check, err)
	}
	claudeRoute, err := agentbaseline.CodexSubscriptionRoute("2026-08-01")
	if err != nil {
		t.Fatal(err)
	}
	claudeRoute.InferenceAuthorities = []string{"api.anthropic.com:443"}
	if claudeRoute.Digest, err = claudeRoute.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*RoleAgent)
		want   string
	}{
		{"a non-OpenAI identity", func(a *RoleAgent) { a.Identity.Provider = "claude" }, "not an OpenAI one"},
		{"a setup token", func(a *RoleAgent) { a.Enrollment.AuthMethod = domain.AuthMethodSetupToken }, "not a ChatGPT OAuth login"},
		{"an API key", func(a *RoleAgent) { a.Enrollment.CredentialMode = domain.CredentialAPIKeyIsolated }, "not a contained subscription"},
		{"no read-only snapshot", func(a *RoleAgent) { a.Enrollment.SupportsReadOnlyAuthSnapshot = false }, "read-only snapshot"},
		{"another route", func(a *RoleAgent) { a.Route = claudeRoute }, "not the ChatGPT subscription route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unfit := agent
			tc.mutate(&unfit)
			check, err := checkCodexWriterJoin(domain.RoleImplementer, unfit, pinned, launch)
			if !errors.Is(err, errCodexWriterRefused) || !strings.Contains(err.Error(), tc.want) ||
				check != domain.AdmissionCheckAgentResolution {
				t.Fatalf("join = %s, %v; want an agent-resolution refusal naming %q", check, err, tc.want)
			}
		})
	}
}

func TestCodexImplementerRefusesAnUnusableSelectionOrGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		expiry time.Duration
		mutate func(t *testing.T, f inputFilesFixture)
		check  domain.AdmissionCheck
		want   string
	}{
		{
			name: "a disabled identity",
			mutate: func(t *testing.T, f inputFilesFixture) {
				disabled := f.identity
				disabled.Enabled = false
				if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
					return tx.RecordAuthIdentity(ctx, disabled, agentTestAt)
				}); err != nil {
					t.Fatal(err)
				}
			},
			check: domain.AdmissionCheckAgentResolution, want: "is disabled",
		},
		{
			name: "a model the enrollment does not offer",
			mutate: func(t *testing.T, f inputFilesFixture) {
				f.recordCatalog(t, f.enrollment.ID, "gpt-other", "high")
			},
			check: domain.AdmissionCheckAgentResolution, want: codexWriterModel,
		},
		{
			name: "an effort the model does not offer",
			mutate: func(t *testing.T, f inputFilesFixture) {
				f.recordCatalog(t, f.enrollment.ID, codexWriterModel, "low")
			},
			check: domain.AdmissionCheckAgentResolution, want: "high",
		},
		{
			name: "an integrity-marked generation",
			mutate: func(t *testing.T, f inputFilesFixture) {
				if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
					_, err := tx.RecordGenerationIntegrityMark(ctx, domain.GenerationIntegrityMark{
						EnrollmentID: f.enrollment.ID, Ordinal: f.generation.Ordinal,
						Finding:    domain.AllCredentialIntegrityFindings[0],
						ObservedAt: agentTestAt.Add(-30 * time.Second),
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
			check: domain.AdmissionCheckGenerationIntegrityMarked, want: "",
		},
		{
			name:   "a login that expires inside the attempt",
			expiry: 30 * time.Minute,
			check:  domain.AdmissionCheckAgentCredentialExpiry, want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expiry := tc.expiry
			if expiry == 0 {
				expiry = 48 * time.Hour
			}
			f := newCodexWriterFixture(t, agentTestAt.Add(expiry), codexWriterPass(t))
			if tc.mutate != nil {
				tc.mutate(t, f)
			}
			_, err := f.resolveCodex(t, domain.RoleImplementer, domain.BackendCordonedHostProcess)
			assertCodexRefusal(t, err, tc.check, tc.want)
		})
	}
}

func TestCodexImplementerAdmitsOnlyTheCurrentGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterPass(t))
	stale := f.generation
	manifest := agentTestDigest("b")
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.ReleaseAuthStoreMutationLease(ctx, f.identity.ID, "inv-adopt-codex", stale.LeaseFence,
			agentTestAt.Add(-55*time.Second)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, f.identity.ID, "inv-renew-codex",
			&domain.LeaseGenerationBinding{
				EnrollmentID: f.enrollment.ID, Generation: stale.Ordinal,
				AuthStoreVolume: codexWriterVolume, StoreManifestDigest: stale.StoreManifestDigest,
			}, agentTestAt.Add(-50*time.Second), agentTestAt.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: f.enrollment.ID, AuthStoreVolume: codexWriterVolume,
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence,
			TokenExpiry:    new(agentTestAt.Add(48 * time.Hour)),
			AccountBinding: f.identity.AccountBinding, RecordedAt: agentTestAt.Add(-40 * time.Second),
		}, agentTestAt.Add(-40*time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	admitted, err := f.resolveCodex(t, domain.RoleImplementer, domain.BackendCordonedHostProcess)
	if err != nil {
		t.Fatal(err)
	}
	if binding := admitted.binding; binding.EnrollmentGeneration != stale.Ordinal+1 ||
		binding.StoreManifestDigest == nil || *binding.StoreManifestDigest != manifest {
		t.Fatalf("binding generation %d manifest %v, want the renewed generation %d",
			binding.EnrollmentGeneration, binding.StoreManifestDigest, stale.Ordinal+1)
	}
}

func TestUnattendedCodexImplementerWaitsForItsHostsCurrentConfiguration(t *testing.T) {
	t.Parallel()
	f := newCodexWriterFixture(t, agentTestAt.Add(48*time.Hour), codexWriterPass(t))
	f.setProjectExecutionMode(new(domain.ExecutionModeCordoned))
	proven := composeProvenDaemonCordon(t, f.store, f.engine)
	if admission, admitted, err := f.admitAs(t, domain.RoleImplementer); err != nil || !admitted ||
		admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("unattended Codex implementer on a proven cordon = %s, %t, %v", admission.Backend, admitted, err)
	}
	changed := proven
	changed.Caps = exec.NewCapabilitySet(exec.CapPostExitExport)
	f.engine.admission.cordons = daemonCordon(changed)
	if _, admitted, err := f.admitAs(t, domain.RoleImplementer); admitted || err == nil {
		t.Fatalf("unattended Codex implementer on a changed configuration = %t, %v; want it held", admitted, err)
	}
}
