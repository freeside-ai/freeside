package integration_test

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func alternateRoleSecondWriter(t *testing.T, p *productionPublicationHarness) {
	t.Helper()
	identity := domain.AuthIdentity{
		ID: "auth-claude-second", Provider: "claude", AccountBinding: "acct-writer-0002",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "claude-second-interim", RefreshStrategy: domain.RefreshExternal,
		},
	}
	enrollment := domain.ClientEnrollment{
		ID: "auth-claude-second/claude_code", AuthIdentityID: identity.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: "anthropic-subscription",
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshExternal, AccountBinding: identity.AccountBinding,
	}
	manifest := productionDigest([]byte("second writer auth store"))
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		if err := storetest.RecordIdentityOnPool(p.ctx, tx, identity, testPoolLimit, fakePublicationTime.Add(-4*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(p.ctx, enrollment, fakePublicationTime.Add(-3*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(p.ctx, identity.ID, "inv-adopt-second",
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, Generation: 0,
				AuthStoreVolume: "claude-second-auth", StoreManifestDigest: new(manifest),
			}, fakePublicationTime.Add(-2*time.Minute), fakePublicationTime.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(p.ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, AuthStoreVolume: "claude-second-auth",
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence,
			AccountBinding: identity.AccountBinding, RecordedAt: fakePublicationTime.Add(-time.Minute),
		}, fakePublicationTime.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFailedRemediationCardOffersNoAlternateAgentSinceARetryWouldDiscardItsReviewedWork(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	bindProductionWriters(t, p)
	alternateRoleSecondWriter(t, p)
	p.startAndRecordExport(t)
	p.advanceBaseBeforePublication(t, "README.md", "conflicting upstream change\n")
	r := p.startHandoffConflictRemediationWith(t, 1, fake.StageScript{
		Outcome: fake.OutcomeFail,
		Result: exec.StageResult{
			Summary: "The provider refused the remediator's credential.", Cause: domain.FailureCauseCredentialExpired,
		},
	})
	cardID := domain.ItemID("execution-failure-" + string(r.id))
	for pass := 0; ; pass++ {
		if pass == 6 {
			t.Fatalf("failure card %q did not open within %d passes", cardID, pass)
		}
		if _, err := p.reconcileLanes(); err != nil {
			t.Fatal(err)
		}
		card, err := p.attention.GetAttentionItem(p.ctx, cardID)
		if err != nil || card.Item.Status != domain.StatusOpen {
			continue
		}
		if card.Item.ExecutionFailure == nil || card.Item.ExecutionFailure.Cause != domain.FailureCauseCredentialExpired {
			t.Fatalf("remediation failure card facts = %+v, want the credential_expired cause", card.Item.ExecutionFailure)
		}
		if card.Item.Offers(domain.ActionRetryWithAlternateAgent) || len(card.Item.AlternateAgents) != 0 {
			t.Fatalf("remediation failure card requests %v offering %+v, want no alternate agent",
				card.Item.RequestedDecision, card.Item.AlternateAgents)
		}
		return
	}
}
