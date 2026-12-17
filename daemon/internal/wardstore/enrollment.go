package wardstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const antigravityHomeHost = domain.DaemonHostID

type AntigravityEnrollment struct {
	store *store.Store
}

func (a *AntigravityEnrollment) Begin(
	ctx context.Context, identity domain.AuthIdentity, bootstrap runnerio.EnrollmentBootstrap,
	holder domain.InvocationID, now, expiresAt time.Time,
) (domain.CLIHeldHomeLease, error) {
	var lease domain.CLIHeldHomeLease
	err := a.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := credential.RecordEnrollingIdentity(ctx, tx, identity, bootstrap.EnableIdentity, now); err != nil {
			return err
		}
		if err := credential.RecordEnrollmentBootstrap(ctx, tx, bootstrap, now); err != nil {
			return err
		}
		var err error
		lease, err = tx.AcquireCLIHeldHomeLease(ctx, bootstrap.Enrollment.ID, antigravityHomeHost,
			bootstrap.Binding.AuthStoreVolume, holder, now, expiresAt)
		return err
	})
	return lease, err
}

func (a *AntigravityEnrollment) BeginReSignIn(
	ctx context.Context, enrollmentID domain.ClientEnrollmentID, holder domain.InvocationID, now, expiresAt time.Time,
) (domain.CLIHeldHomeLease, domain.ClientEnrollment, domain.EnrollmentGeneration, error) {
	var (
		lease      domain.CLIHeldHomeLease
		enrollment domain.ClientEnrollment
		last       domain.EnrollmentGeneration
	)
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if enrollment, err = tx.GetClientEnrollment(ctx, enrollmentID); err != nil {
			return err
		}
		if !enrollment.AuthMethod.SignsInPerHost() {
			return fmt.Errorf("client enrollment %s uses auth method %s; only a cli_held sign-in is re-signed in",
				enrollment.ID, enrollment.AuthMethod)
		}
		last, err = tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, antigravityHomeHost)
		if errors.Is(err, store.ErrNotFound) {
			last, err = tx.LatestHostlessSignIn(ctx, enrollment.ID)
		}
		if err != nil {
			return fmt.Errorf("client enrollment %s has no home to sign in again: %w", enrollment.ID, err)
		}
		lease, err = tx.AcquireCLIHeldHomeLease(
			ctx, enrollment.ID, antigravityHomeHost, last.AuthStoreVolume, holder, now, expiresAt)
		return err
	})
	if err != nil {
		return domain.CLIHeldHomeLease{}, domain.ClientEnrollment{}, domain.EnrollmentGeneration{}, err
	}
	return lease, enrollment, last, nil
}

func (a *AntigravityEnrollment) ReleaseSignIn(
	ctx context.Context, lease domain.CLIHeldHomeLease, releasedAt time.Time,
) error {
	err := a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseCLIHeldHomeLease(
			ctx, lease.EnrollmentID, lease.ExecutionHostID, lease.Holder, lease.Fence, releasedAt)
	})
	if errors.Is(err, store.ErrLeaseNotHeld) || errors.Is(err, store.ErrLeaseWindowRegresses) {
		return fmt.Errorf("%w: %w", ward.ErrLeaseWindowEnded, err)
	}
	return err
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

func currentAdoptable(
	ctx context.Context, tx *store.ReadTx, enrollment domain.ClientEnrollment,
) (domain.EnrollmentGeneration, error) {
	if enrollment.AuthMethod.SignsInPerHost() {
		return tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, antigravityHomeHost)
	}
	return tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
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
			current, err := currentAdoptable(ctx, tx, candidate)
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
