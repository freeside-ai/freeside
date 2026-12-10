package integration_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func runUsageByInvocation(
	t *testing.T, p *productionPublicationHarness,
) map[domain.InvocationID][]domain.UsageObservation {
	t.Helper()
	var observations []domain.UsageObservation
	if err := p.store.ReadUsage(p.ctx, func(tx *store.UsageReadTx) error {
		var err error
		observations, err = tx.ListRunUsageObservations(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	byInvocation := map[domain.InvocationID][]domain.UsageObservation{}
	for _, observation := range observations {
		id := domain.InvocationID(observation.InvocationID)
		byInvocation[id] = append(byInvocation[id], observation)
	}
	return byInvocation
}

func bindProductionWriters(t *testing.T, p *productionPublicationHarness) {
	t.Helper()
	identity := domain.AuthIdentity{
		ID: "auth-claude-writer", Provider: "claude", AccountBinding: "acct-writer-0001",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "claude-writer-interim", RefreshStrategy: domain.RefreshExternal,
		},
	}
	enrollment := domain.ClientEnrollment{
		ID: "auth-claude-writer/claude_code", AuthIdentityID: identity.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: "anthropic-subscription",
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, AccountBinding: identity.AccountBinding,
	}
	manifest := productionDigest([]byte("writer auth store"))
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		if err := storetest.RecordIdentityOnPool(p.ctx, tx, identity, testPoolLimit, fakePublicationTime.Add(-4*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(p.ctx, enrollment, fakePublicationTime.Add(-3*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(p.ctx, identity.ID, "inv-adopt-writer",
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, Generation: 0,
				AuthStoreVolume: "claude-writer-auth", StoreManifestDigest: new(manifest),
			}, fakePublicationTime.Add(-2*time.Minute), fakePublicationTime.Add(10*time.Minute))
		if err != nil {
			return err
		}
		if _, err := tx.AppendEnrollmentGeneration(p.ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, AuthStoreVolume: "claude-writer-auth",
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence,
			AccountBinding: identity.AccountBinding, RecordedAt: fakePublicationTime.Add(-time.Minute),
		}, fakePublicationTime.Add(-time.Minute)); err != nil {
			return err
		}
		adapter, err := agentbaseline.ClaudeWardAdapter()
		if err != nil {
			return err
		}
		record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
			AdapterDigest: adapter.Digest, RunnerClass: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
			ProvedCapabilities: domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
				domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract),
			ProvedAt: fakePublicationTime.Add(-time.Minute),
		})
		if err != nil {
			return err
		}
		_, err = tx.RecordAdapterConformance(p.ctx, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	model := agentbaseline.Selection{Model: "claude-writer-test", Effort: domain.EffortHigh}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: enrollment,
		Writers: map[domain.RoleName]agentbaseline.Selection{
			domain.RoleSpecifier: model, domain.RoleImplementer: model, domain.RoleRemediator: model,
		},
		TermsBasisDate: "2026-07-01",
		Prompts: map[domain.RoleName]agentbaseline.Prompt{
			domain.RoleImplementer: {Name: "implementer", Digest: productionDigest([]byte("prompt package"))},
			domain.RoleRemediator:  {Name: "remediator", Digest: p.remediationPromptPackage},
		},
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
	p.agents = &engine.AgentSelection{
		Tree: tree, LineupRevision: revision, Launch: agentbaseline.RoleLaunch,
		EffectiveEgress: []string{"api.anthropic.com:443"}, AttemptBudget: time.Hour, ExpiryMargin: 5 * time.Minute,
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
}

func loopbackClaudeUsageAt(t *testing.T, observedAt time.Time) *exec.ClaudeUsageCapture {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "exec", "claude", "testdata", "claude_usage_loopback_turn.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	capture := claude.ExtractUsageCapture(body, observedAt)
	if capture == nil {
		t.Fatal("the loopback fixture carries no usage capture")
	}
	return capture
}
