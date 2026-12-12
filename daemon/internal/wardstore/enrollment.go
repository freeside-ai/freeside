package wardstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type AntigravityEnrollment struct {
	*credential.EnrollmentStore
	store *store.Store
}

func (a *AntigravityEnrollment) BeginReSignIn(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, domain.ClientEnrollment, domain.EnrollmentGeneration, error) {
	var (
		lease      domain.AuthStoreMutationLease
		enrollment domain.ClientEnrollment
		current    domain.EnrollmentGeneration
	)
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if enrollment, err = tx.GetClientEnrollment(ctx, enrollmentID); err != nil {
			return err
		}
		if enrollment.AuthMethod != domain.AuthMethodCLIHeld {
			return fmt.Errorf("client enrollment %s uses auth method %s; only a cli_held sign-in is re-signed in",
				enrollment.ID, enrollment.AuthMethod)
		}
		if current, err = tx.CurrentEnrollmentGeneration(ctx, enrollment.ID); err != nil {
			return fmt.Errorf("client enrollment %s has no generation to sign in again: %w", enrollment.ID, err)
		}
		lease, err = tx.AcquireAuthStoreMutationLeaseBound(ctx, enrollment.AuthIdentityID, holder,
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, Generation: current.Ordinal, AuthStoreVolume: current.AuthStoreVolume,
			}, now, expiresAt)
		if err != nil {
			return err
		}
		if !lease.AcquiredAt.Equal(now) || !lease.ExpiresAt.Equal(expiresAt) {
			return errors.New("begin Antigravity re-sign-in: acquisition converged on an existing lease window")
		}
		_, err = tx.EndAntigravityCallApproval(ctx, enrollment.ID, now)
		return err
	})
	if err != nil {
		return domain.AuthStoreMutationLease{}, domain.ClientEnrollment{}, domain.EnrollmentGeneration{}, err
	}
	return lease, enrollment, current, nil
}

func (a *AntigravityEnrollment) AppendSignedInGeneration(
	ctx context.Context, generation domain.EnrollmentGeneration, kinds []domain.AntigravityCallKind, now time.Time,
) (domain.EnrollmentGeneration, error) {
	var stamped domain.EnrollmentGeneration
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if stamped, err = tx.AppendEnrollmentGeneration(ctx, generation, now); err != nil {
			return err
		}
		if len(kinds) == 0 {
			return nil
		}
		return tx.RecordAntigravityCallApproval(ctx, domain.AntigravityCallApproval{
			EnrollmentID: stamped.EnrollmentID, Generation: stamped.Ordinal, Kinds: kinds, ApprovedAt: now,
		})
	})
	return stamped, err
}

type Adoption struct {
	*credential.EnrollmentStore
	store *store.Store
}

func (a *Adoption) Enrolled(
	ctx context.Context, identity domain.AuthIdentityID, client domain.HarnessClientKind,
) (domain.ClientEnrollment, domain.EnrollmentGeneration, bool, error) {
	var (
		enrollment domain.ClientEnrollment
		generation domain.EnrollmentGeneration
		found      bool
	)
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		enrollments, err := tx.ListClientEnrollments(ctx, identity)
		if err != nil {
			return err
		}
		for _, candidate := range enrollments {
			if candidate.HarnessClient != client {
				continue
			}
			current, err := tx.CurrentEnrollmentGeneration(ctx, candidate.ID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if found {
				return fmt.Errorf("auth identity %s holds more than one %s enrollment", identity, client)
			}
			enrollment, generation, found = candidate, current, true
		}
		return nil
	})
	if err != nil {
		return domain.ClientEnrollment{}, domain.EnrollmentGeneration{}, false, err
	}
	return enrollment, generation, found, nil
}
