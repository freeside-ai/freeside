package engine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type alternateAgentOfferSeed struct {
	identity    domain.AuthIdentityID
	enrollment  domain.ClientEnrollmentID
	route       string
	disabled    bool
	tokenExpiry *time.Time
}

func (f *agentAdmissionFixture) alternateAgentOfferSeed(t *testing.T, seed alternateAgentOfferSeed) domain.ClientEnrollment {
	t.Helper()
	ctx := context.Background()
	identity := f.identity
	identity.ID, identity.AccountBinding = seed.identity, "acct-"+string(seed.identity)
	identity.Interim.AuthStoreVolume = string(seed.identity) + "-interim"
	identity.Enabled = !seed.disabled
	enrollment := f.enrollment
	enrollment.ID, enrollment.AuthIdentityID = seed.enrollment, identity.ID
	enrollment.AccountBinding = identity.AccountBinding
	if seed.route != "" {
		enrollment.Route = seed.route
	}
	if seed.tokenExpiry != nil {
		enrollment.AuthMethod = domain.AuthMethodOAuth
	}
	volume := string(seed.identity) + "-generation"
	manifest := agentTestDigest("6")
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, identity, agentTestAt.Add(-4*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, enrollment, agentTestAt.Add(-3*time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity.ID, domain.InvocationID("inv-adopt-"+string(seed.identity)),
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, AuthStoreVolume: volume, StoreManifestDigest: new(manifest),
			}, agentTestAt.Add(-2*time.Minute), agentTestAt.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, AuthStoreVolume: volume, StoreManifestDigest: new(manifest),
			LeaseFence: lease.Fence, AccountBinding: identity.AccountBinding, TokenExpiry: seed.tokenExpiry,
			RecordedAt: agentTestAt.Add(-time.Minute),
		}, agentTestAt.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return enrollment
}

func alternateAgentOfferEnrollments(offers []domain.AlternateAgentOffer) []domain.ClientEnrollmentID {
	var enrollments []domain.ClientEnrollmentID
	for _, offer := range offers {
		enrollments = append(enrollments, offer.Enrollment)
	}
	return enrollments
}

func TestAlternateOffersAreSortedByEnrollmentNotByIdentity(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	late := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{identity: "a-identity", enrollment: "z-enrollment/claude_code"})
	early := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{identity: "b-identity", enrollment: "y-enrollment/claude_code"})
	got := alternateAgentOfferEnrollments(f.offers(t, failure))
	if want := []domain.ClientEnrollmentID{early.ID, late.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offered enrollments = %v, want %v", got, want)
	}
}

func TestAlternateOffersLeaveOutADisabledIdentity(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	enabled := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{identity: "enabled", enrollment: "enabled/claude_code"})
	f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{
		identity: "disabled", enrollment: "disabled/claude_code", disabled: true,
	})
	if got, want := alternateAgentOfferEnrollments(f.offers(t, failure)), []domain.ClientEnrollmentID{enabled.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offered enrollments = %v, want only %v", got, want)
	}
}

func TestAlternateOffersLeaveOutAMarkedGeneration(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	clean := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{identity: "clean", enrollment: "clean/claude_code"})
	marked := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{identity: "marked", enrollment: "marked/claude_code"})
	f.markCurrentGeneration(t, marked.ID)
	if got, want := alternateAgentOfferEnrollments(f.offers(t, failure)), []domain.ClientEnrollmentID{clean.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offered enrollments = %v, want only %v", got, want)
	}
}

func TestAlternateOffersLeaveOutAGenerationExpiringBeforeTheAttemptAndMargin(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	offeredAt := agentTestAt.Add(time.Minute)
	lasting := offeredAt.Add(f.selection.AttemptBudget + f.selection.ExpiryMargin + time.Minute)
	expiring := offeredAt.Add(f.selection.AttemptBudget + f.selection.ExpiryMargin - time.Minute)
	kept := f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{
		identity: "lasting", enrollment: "lasting/claude_code", tokenExpiry: &lasting,
	})
	f.alternateAgentOfferSeed(t, alternateAgentOfferSeed{
		identity: "expiring", enrollment: "expiring/claude_code", tokenExpiry: &expiring,
	})
	if got, want := alternateAgentOfferEnrollments(f.offers(t, failure)), []domain.ClientEnrollmentID{kept.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offered enrollments = %v, want only %v", got, want)
	}
}

func TestAlternateOffersNeedARouteAdmittingTheDaemonsEgress(t *testing.T) {
	t.Parallel()
	f := newAgentAdmissionFixture(t)
	_, second := f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	if got, want := alternateAgentOfferEnrollments(f.offers(t, failure)), []domain.ClientEnrollmentID{second.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offered enrollments = %v, want %v", got, want)
	}
	f.selection.EffectiveEgress = append(f.selection.EffectiveEgress, "egress.example:443")
	if got := f.offers(t, failure); got != nil {
		t.Fatalf("offers under an egress the route lacks = %+v, want none", got)
	}
}

func TestAlternateOffersForARoleWithNoLineupLineAreNoneWithoutError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	failure := f.failImplementer(t, domain.FailureCauseQuota)
	failure.role = domain.RoleReviewer
	if _, err := lineupLine(f.selection.Tree, failure.role); err == nil {
		t.Fatalf("the fixture's lineup has a %s line", failure.role)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		offers, err := f.selection.alternateAgentOffers(ctx, tx, failure, agentTestAt.Add(time.Minute))
		if err != nil || offers != nil {
			t.Errorf("offers for a role with no lineup line = %+v, %v; want none and no error", offers, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
