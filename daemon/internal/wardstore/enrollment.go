package wardstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func recordEnrollingIdentity(
	ctx context.Context, tx *store.WriteTx, identity domain.AuthIdentity, enable bool, now time.Time,
) error {
	stored, err := tx.GetAuthIdentity(ctx, identity.ID)
	if errors.Is(err, store.ErrNotFound) {
		if identity.CostOwner == "" {
			return fmt.Errorf("new auth identity %s needs a cost owner", identity.ID)
		}
		return tx.RecordAuthIdentity(ctx, identity, now)
	}
	if err != nil {
		return err
	}
	if !stored.SameFixedBindings(identity) {
		return fmt.Errorf("existing auth identity %s has incompatible fixed bindings: %w",
			identity.ID, domain.ErrImmutableTransition)
	}
	next := stored
	switch stored.AccountBinding {
	case identity.AccountBinding:
	case "":
		next.AccountBinding = identity.AccountBinding
	default:
		return fmt.Errorf("auth identity %s is bound to a different account: %w",
			identity.ID, domain.ErrAccountBindingMismatch)
	}
	if identity.CostOwner != "" && stored.CostOwner != identity.CostOwner {
		if stored.CostOwner != "" {
			return fmt.Errorf("auth identity %s has cost owner %q, not %q",
				identity.ID, stored.CostOwner, identity.CostOwner)
		}
		next.CostOwner = identity.CostOwner
	}
	if next.CostOwner == "" {
		return fmt.Errorf("auth identity %s has no cost owner; name one to enroll it", identity.ID)
	}
	if enable {
		if err := refuseEnablingAnEnrolledIdentity(ctx, &tx.InternalTx, identity.ID); err != nil {
			return err
		}
		next.Enabled = true
	}
	if next == stored {
		return nil
	}
	return tx.RecordAuthIdentity(ctx, next, now)
}

func refuseEnablingAnEnrolledIdentity(
	ctx context.Context, tx *store.InternalTx, identity domain.AuthIdentityID,
) error {
	enrollments, err := tx.ListClientEnrollments(ctx, identity)
	if err != nil {
		return err
	}
	for _, enrollment := range enrollments {
		_, err := tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("auth identity %s is already enrolled (%s), so enrollment will not enable it",
			identity, enrollment.ID)
	}
	return nil
}

func recordEnrollmentBootstrap(
	ctx context.Context, tx *store.WriteTx, bootstrap ward.EnrollmentBootstrap, now time.Time,
) error {
	enrollment := bootstrap.Enrollment
	if bootstrap.Binding.EnrollmentID != enrollment.ID || bootstrap.Binding.Generation != 0 {
		return errors.New("enrollment bootstrap binding does not name its enrollment's first generation")
	}
	existing, err := tx.GetClientEnrollment(ctx, enrollment.ID)
	if errors.Is(err, store.ErrNotFound) {
		return tx.RecordClientEnrollment(ctx, enrollment, now)
	}
	if err != nil {
		return err
	}
	if existing != enrollment {
		return fmt.Errorf("client enrollment %s: %w", enrollment.ID, ward.ErrEnrollmentExists)
	}
	_, err = tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("client enrollment %s: %w", enrollment.ID, ward.ErrEnrollmentExists)
}

type ClaudeEnrollment struct {
	store *store.Store
}

func (a *ClaudeEnrollment) Begin(
	ctx context.Context,
	identity domain.AuthIdentity,
	bootstrap ward.EnrollmentBootstrap,
	holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := recordEnrollingIdentity(ctx, tx, identity, bootstrap.EnableIdentity, now); err != nil {
			return err
		}
		if err := recordEnrollmentBootstrap(ctx, tx, bootstrap, now); err != nil {
			return err
		}
		binding := bootstrap.Binding
		var err error
		lease, err = tx.AcquireAuthStoreMutationLeaseBound(ctx, identity.ID, holder, &binding, now, expiresAt)
		if err != nil {
			return err
		}
		if !lease.AcquiredAt.Equal(now) || !lease.ExpiresAt.Equal(expiresAt) {
			return errors.New("begin Claude enrollment: acquisition converged on an existing lease window")
		}
		return nil
	})
	return lease, err
}

func (a *ClaudeEnrollment) BeginReSignIn(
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

func (a *ClaudeEnrollment) AppendGeneration(
	ctx context.Context, generation domain.EnrollmentGeneration, now time.Time,
) (domain.EnrollmentGeneration, error) {
	var stamped domain.EnrollmentGeneration
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		stamped, err = tx.AppendEnrollmentGeneration(ctx, generation, now)
		return err
	})
	return stamped, err
}

func (a *ClaudeEnrollment) AppendSignedInGeneration(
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
	*ClaudeEnrollment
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
