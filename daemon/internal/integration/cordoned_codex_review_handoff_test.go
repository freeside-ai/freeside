package integration_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type recordedCodexReview struct {
	*fake.ReviewSource
	events   []byte
	now      func() time.Time
	requests []exec.ReviewRequest
}

func (s *recordedCodexReview) RequestReview(ctx context.Context, id domain.InvocationID, req exec.ReviewRequest) error {
	outcome := reviewjournal.NormalizeCodexReview(id, req, reviewjournal.CodexReviewCollection{
		Events: s.events, Result: reviewjournal.CodexReviewFinalMessage(s.events),
		ConfigurationDigest: fake.DefaultReviewConfigurationDigest,
	}, s.now)
	if err := outcome.VerifyCodexEvidence(); err != nil {
		return err
	}
	if outcome.Result == nil {
		return errors.New(outcome.Failure)
	}
	s.requests = append(s.requests, req)
	s.Script(id, fake.ReviewScript{Outcome: fake.OutcomeComplete, Result: *outcome.Result})
	return s.ReviewSource.RequestReview(ctx, id, req)
}

func bindCodexReviewer(t *testing.T, p *productionPublicationHarness) engine.ReviewAdmitter {
	t.Helper()
	identity := domain.AuthIdentity{
		ID: "auth-codex-review", Provider: domain.AuthProviderOpenAI, AccountBinding: "acct-review-0001",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "/private/auth.json", RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		},
	}
	enrollment := domain.ClientEnrollment{
		ID: "auth-codex-review/codex_cli", AuthIdentityID: identity.ID,
		HarnessClient: domain.HarnessClientCodexCLI, Route: agentbaseline.DefaultCodexRoute,
		AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true, AccountBinding: identity.AccountBinding,
	}
	manifest := productionDigest([]byte("codex auth store"))
	at := fakePublicationTime.Add(-4 * time.Minute)
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		if err := storetest.RecordIdentityOnPool(p.ctx, tx, identity, testPoolLimit, at); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(p.ctx, enrollment, at.Add(time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(p.ctx, identity.ID, "inv-adopt-codex-review",
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, AuthStoreVolume: identity.Interim.AuthStoreVolume, StoreManifestDigest: &manifest,
			}, at.Add(2*time.Minute), at.Add(14*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(p.ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, AuthStoreVolume: identity.Interim.AuthStoreVolume,
			StoreManifestDigest: &manifest, LeaseFence: lease.Fence,
			AccountBinding: identity.AccountBinding, TokenExpiry: new(at.Add(24 * time.Hour)), RecordedAt: at.Add(3 * time.Minute),
		}, at.Add(3*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	provider, ok := reviewjournal.LookupRoutedReviewProvider(domain.HarnessClientCodexCLI)
	if !ok {
		t.Fatal("Codex has no routed review provider")
	}
	role := daemoncompose.ReviewRole(domain.RoleReviewer, provider, []string{"chatgpt.com:443"})
	writer := agentbaseline.Selection{Model: "claude-writer-test", Effort: domain.EffortHigh}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: domain.ClientEnrollment{
			ID: "auth-claude-writer/claude_code", AuthIdentityID: "auth-claude-writer",
			HarnessClient: domain.HarnessClientClaudeCode, Route: agentbaseline.DefaultClaudeRoute,
			AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, AccountBinding: "acct-writer-0001",
		},
		CodexEnrollment: &enrollment,
		Writers: map[domain.RoleName]agentbaseline.Selection{
			domain.RoleSpecifier: writer, domain.RoleImplementer: writer, domain.RoleRemediator: writer,
		},
		ReviewModel: "gpt-6.1-sol", ReviewEffort: domain.EffortHigh, TermsBasisDate: "2026-10-01",
		Prompts: map[domain.RoleName]agentbaseline.Prompt{
			domain.RoleImplementer: {Name: "implementer", Digest: productionDigest([]byte("prompt package"))},
			domain.RoleReviewer:    {Name: role.PromptName, Digest: role.PromptDigest},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	selection := engine.AgentSelection{Launch: agentbaseline.RoleLaunch}
	if selection.LineupRevision, err = agenttree.Revision(files); err != nil {
		t.Fatal(err)
	}
	if selection.Tree, err = agenttree.Parse(files); err != nil {
		t.Fatal(err)
	}
	return func(
		ctx context.Context, _ domain.RoleName, runID domain.RunID,
		id domain.InvocationID, class domain.RunnerBackendClass, at time.Time,
	) (domain.ReviewAdmission, error) {
		return selection.AdmitReview(ctx, p.store, role, runID, id, class, at)
	}
}

func (p *productionPublicationHarness) recordCodexReviewProof(t *testing.T, proved ...domain.LaunchCapability) {
	t.Helper()
	adapter, err := agentbaseline.CodexReviewAdapter()
	if err != nil {
		t.Fatal(err)
	}
	record, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: adapter.Digest, RunnerClass: domain.BackendCordonedHostProcess, Launch: new(domain.StageNameReview),
		Outcome: domain.ConformancePassed, ProvedCapabilities: domain.NewLaunchCapabilitySet(proved...), ProvedAt: p.now.UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(p.ctx, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (p *productionPublicationHarness) readyItems(t *testing.T) []domain.AttentionItem {
	t.Helper()
	var ready []domain.AttentionItem
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(p.ctx)
		for _, item := range items {
			if item.Value.Type == domain.AttentionReadyForFinalReview {
				ready = append(ready, item.Value)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ready
}

func TestACordonedTaskReachesReadyOnlyAfterAProvedCodexReviewOfItsHead(t *testing.T) {
	t.Parallel()
	p, port := newMovedProjectHarness(t, mixedRecipe, movedProject{})
	storeImageProjectAuthority(t, p, true)
	p.reviewAdmission = bindCodexReviewer(t, p)
	source := &recordedCodexReview{
		ReviewSource: p.reviewer, now: func() time.Time { return p.now.UTC() },
		events: []byte(`{"type":"thread.started","thread_id":"t"}` + "\n" + `{"type":"turn.started"}` + "\n" +
			`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"{\"findings\":[]}"}}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":3,"cached_input_tokens":0,"output_tokens":2}}` + "\n"),
	}
	p.reviewSource = source
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.startAndRecordExport(t)

	withoutReadTools := []domain.LaunchCapability{
		domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
	}
	id := engine.ProductionReviewInvocationID(p.runID, 1)
	for _, name := range []string{"no proof", "a proof without read tools"} {
		if name != "no proof" {
			p.recordCodexReviewProof(t, withoutReadTools...)
		}
		result, err := p.reconcileLanes()
		if err != nil || result.ReadyItemsCreated != 0 {
			t.Fatalf("%s: result = %#v, %v", name, result, err)
		}
		if ready := p.readyItems(t); len(ready) != 0 || len(source.requests) != 0 {
			t.Fatalf("%s: %d ready items after %d review requests, want none", name, len(ready), len(source.requests))
		}
		if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			hold, found, err := tx.GetRunHold(p.ctx, p.runID)
			if err != nil || !found || hold.Reason != domain.HoldAdmissionPolicyRefused ||
				hold.Detail == nil || hold.Detail.Check != domain.AdmissionCheckAgentLaunchCoverage {
				t.Fatalf("%s: run hold = %+v, %t, %v; want the launch-coverage refusal", name, hold, found, err)
			}
			if _, err := tx.GetReviewAdmission(p.ctx, id); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("%s: the held review stored an admission: %v", name, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		p.now = p.now.Add(2 * time.Minute)
	}

	p.recordCodexReviewProof(t, append(withoutReadTools, domain.LaunchCapReadTools)...)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("proved review: result = %#v, %v", result, err)
	}
	ready := p.readyItems(t)
	if len(ready) != 1 || ready[0].Status != domain.StatusOpen || ready[0].PRHeadSHA != p.replay.HeadSHA {
		t.Fatalf("ready items = %#v, want one open item for %s", ready, p.replay.HeadSHA)
	}
	if len(source.requests) != 1 || source.requests[0].HeadSHA != p.replay.HeadSHA {
		t.Fatalf("review requests = %#v, want one of the verified head", source.requests)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		record, err := tx.LatestReviewRecord(p.ctx, p.runID)
		if err != nil {
			return err
		}
		admission, err := tx.GetReviewAdmission(p.ctx, id)
		if err != nil {
			return err
		}
		if record.InvocationID != id || record.HeadSHA != p.replay.HeadSHA || record.Outcome != domain.ReviewClean ||
			!admission.Cordoned() || admission.AgentBinding.HarnessClient != domain.HarnessClientCodexCLI ||
			admission.AgentBinding.RouteModelID != "gpt-6.1-sol" || admission.AgentBinding.NativeEffort != "high" {
			t.Fatalf("review record = %+v under admission %+v", record, admission)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertNoWardVerification(t, p, port)
	t.Logf("head=%s review=%s outcome=clean ready=%s", p.replay.HeadSHA, id, ready[0].ID)
}
