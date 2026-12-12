package credential

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func RecordEnrollingIdentity(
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

func RecordEnrollmentBootstrap(
	ctx context.Context, tx *store.WriteTx, bootstrap runnerio.EnrollmentBootstrap, now time.Time,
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
		return fmt.Errorf("client enrollment %s: %w", enrollment.ID, runnerio.ErrEnrollmentExists)
	}
	_, err = tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("client enrollment %s: %w", enrollment.ID, runnerio.ErrEnrollmentExists)
}

type EnrollmentStore struct {
	store *store.Store
}

func NewEnrollmentStore(st *store.Store) *EnrollmentStore {
	return &EnrollmentStore{store: st}
}

func (a *EnrollmentStore) Begin(
	ctx context.Context,
	identity domain.AuthIdentity,
	bootstrap runnerio.EnrollmentBootstrap,
	holder domain.InvocationID,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	return a.begin(ctx, identity, bootstrap, holder, now, expiresAt, func(*store.ReadTx) error { return nil })
}

func (a *EnrollmentStore) begin(
	ctx context.Context,
	identity domain.AuthIdentity,
	bootstrap runnerio.EnrollmentBootstrap,
	holder domain.InvocationID,
	now, expiresAt time.Time,
	admitStore func(*store.ReadTx) error,
) (domain.AuthStoreMutationLease, error) {
	var lease domain.AuthStoreMutationLease
	err := a.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := RecordEnrollingIdentity(ctx, tx, identity, bootstrap.EnableIdentity, now); err != nil {
			return err
		}
		if err := RecordEnrollmentBootstrap(ctx, tx, bootstrap, now); err != nil {
			return err
		}
		if err := admitStore(&tx.ReadTx); err != nil {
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

func (a *EnrollmentStore) AppendGeneration(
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
