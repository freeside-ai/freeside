package storetest

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func SignInAntigravity(
	t testing.TB, st *store.Store, enrollment domain.ClientEnrollmentID, host domain.ExecutionHostID,
	volume string, at time.Time, kinds ...domain.AntigravityCallKind,
) domain.EnrollmentGeneration {
	t.Helper()
	ctx := t.Context()
	var generation domain.EnrollmentGeneration
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		recorded, err := tx.GetClientEnrollment(ctx, enrollment)
		if err != nil {
			return err
		}
		lease, err := tx.AcquireCLIHeldHomeLease(ctx, enrollment, host, volume, "sign-in", at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		if generation, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment, AuthStoreVolume: volume, LeaseFence: lease.Fence,
			AccountBinding: recorded.AccountBinding, RecordedAt: at, ExecutionHostID: host,
		}, at); err != nil {
			return err
		}
		if len(kinds) > 0 {
			if err := tx.RecordAntigravityCallApproval(ctx, domain.AntigravityCallApproval{
				EnrollmentID: enrollment, Generation: generation.Ordinal, Kinds: kinds, ApprovedAt: at,
			}); err != nil {
				return err
			}
		}
		return tx.ReleaseCLIHeldHomeLease(ctx, enrollment, host, "sign-in", lease.Fence, at)
	}); err != nil {
		t.Fatalf("sign in to Antigravity on %s: %v", host, err)
	}
	return generation
}
