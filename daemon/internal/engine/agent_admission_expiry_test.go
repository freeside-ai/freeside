package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAgentAdmissionCredentialMustOutliveTheDeadlineAndTheMargin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		expiry  time.Duration
		refused bool
	}{
		{name: "expires before the attempt deadline", expiry: 30 * time.Minute, refused: true},
		{name: "expires inside the margin past the deadline", expiry: 62 * time.Minute, refused: true},
		{name: "outlives the deadline and the margin", expiry: 66 * time.Minute, refused: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAgentAdmissionFixture(t)
			f.selection.AttemptBudget, f.selection.ExpiryMargin = time.Hour, 5*time.Minute
			enrollment := agentAdmissionAddOAuthEnrollment(t, f, agentTestAt.Add(tc.expiry))
			writer := *f.lineSelection(t, agentTestWriterAgent)
			writer.EnrollmentID = enrollment.ID
			f.submitLineSelection(t, domain.RoleImplementer, &writer)
			_, err := resolveAgentAdmission(context.Background(), f.store, f.selection, f.run.ID, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff,
				agentTestPrompts[domain.RoleImplementer].Digest, agentTestAt)
			if !tc.refused {
				if err != nil {
					t.Fatalf("resolveAgentAdmission = %v, want admitted", err)
				}
				return
			}
			if !errors.Is(err, ErrAgentNotAdmissible) || !strings.Contains(err.Error(), domain.ErrGenerationExpiryInsufficient.Error()) {
				t.Fatalf("resolveAgentAdmission = %v, want an expiry refusal", err)
			}
			if detail := admissionRefusalDetail(err); detail == nil || detail.Check != domain.AdmissionCheckAgentCredentialExpiry {
				t.Fatalf("hold detail = %s, want the credential expiry check", renderDetail(detail))
			}
		})
	}
}

func agentAdmissionAddOAuthEnrollment(t *testing.T, f *agentAdmissionFixture, expiry time.Time) domain.ClientEnrollment {
	t.Helper()
	ctx := context.Background()
	identity, enrollment := f.identity, f.enrollment
	identity.ID, identity.AccountBinding = "claude-oauth", "acct-claude-oauth"
	identity.Interim.AuthStoreVolume = "claude-oauth-interim"
	enrollment.ID, enrollment.AuthIdentityID = "claude-oauth/claude_code", identity.ID
	enrollment.AccountBinding, enrollment.AuthMethod = identity.AccountBinding, domain.AuthMethodOAuth
	manifest := agentTestDigest("6")
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, identity, agentTestAt.Add(-4*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, enrollment, agentTestAt.Add(-3*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity.ID, "inv-adopt-claude-oauth",
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, AuthStoreVolume: "claude-oauth-generation", StoreManifestDigest: new(manifest),
			}, agentTestAt.Add(-2*time.Minute), agentTestAt.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, AuthStoreVolume: "claude-oauth-generation",
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence, TokenExpiry: new(expiry),
			AccountBinding: identity.AccountBinding, RecordedAt: agentTestAt.Add(-time.Minute),
		}, agentTestAt.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return enrollment
}
