package wardstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const DefaultCredentialReadHold = 2 * time.Minute

var (
	ErrCredentialReadUnsupported = errors.New(
		"credential read: the enrollment is not a Claude Code setup-token enrollment")
	ErrCredentialReadMutationLeaseLive = errors.New(
		"credential read: the identity's mutation lease is live")
	ErrCredentialReadGenerationChanged = errors.New(
		"credential read: the enrollment's current generation is not the one asked for")
	ErrCredentialReadHoldEnded = errors.New(
		"credential read: the read hold ended before the read finished")
	ErrCredentialReadDigestMismatch = errors.New(
		"credential read: the store matches neither digest the generation could have recorded")
)

var errCredentialReadNilDependency = errors.New("credential read: nil dependency")

type CredentialReader struct {
	Store          *store.Store
	ReadSetupToken func(ctx context.Context, volume string) (ward.SetupTokenRead, error)
	Now            func() time.Time
	HoldDuration   time.Duration
}

func (r CredentialReader) Read(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) (runnerio.SetupToken, error) {
	if r.Now == nil {
		return runnerio.SetupToken{}, errCredentialReadNilDependency
	}
	enrollment, err := r.enrollment(ctx, id)
	if err != nil {
		return runnerio.SetupToken{}, err
	}
	holdFor := r.HoldDuration
	if holdFor == 0 {
		holdFor = DefaultCredentialReadHold
	}
	if holdFor < 0 {
		return runnerio.SetupToken{}, errors.New("credential read: negative hold duration")
	}
	holder, err := newCredentialReadHolder()
	if err != nil {
		return runnerio.SetupToken{}, err
	}
	readCtx, cancel := context.WithTimeout(ctx, holdFor)
	defer cancel()
	acquiredAt := r.Now()
	var hold domain.AuthStoreReadHold
	err = r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		hold, err = tx.AcquireAuthStoreReadHold(
			ctx, enrollment.AuthIdentityID, holder, acquiredAt, acquiredAt.Add(holdFor))
		return err
	})
	if errors.Is(err, store.ErrLeaseHeld) {
		return runnerio.SetupToken{}, ErrCredentialReadMutationLeaseLive
	}
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("credential read: %w", err)
	}
	defer r.releaseHold(ctx, hold)

	token, err := r.read(readCtx, enrollment.ID, ordinal)
	if err != nil {
		return runnerio.SetupToken{}, err
	}
	err = r.Store.WriteInternal(readCtx, func(tx *store.InternalTx) error {
		held, err := tx.GetAuthStoreReadHold(readCtx, enrollment.AuthIdentityID, holder)
		if err != nil {
			return err
		}
		if !held.HeldAt(r.Now().UTC()) {
			return ErrCredentialReadHoldEnded
		}
		current, err := tx.CurrentEnrollmentGeneration(readCtx, enrollment.ID)
		if err != nil {
			return err
		}
		if current.Ordinal != ordinal {
			return ErrCredentialReadGenerationChanged
		}
		return nil
	})
	if err != nil {
		return runnerio.SetupToken{}, wrapCredentialRead(err)
	}
	return token, nil
}

func (r CredentialReader) ReadUnheld(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) (runnerio.SetupToken, error) {
	enrollment, err := r.enrollment(ctx, id)
	if err != nil {
		return runnerio.SetupToken{}, err
	}
	token, err := r.read(ctx, enrollment.ID, ordinal)
	if err != nil {
		return runnerio.SetupToken{}, err
	}
	if _, err := r.currentGeneration(ctx, enrollment.ID, ordinal); err != nil {
		return runnerio.SetupToken{}, err
	}
	return token, nil
}

func (r CredentialReader) enrollment(
	ctx context.Context, id domain.ClientEnrollmentID,
) (domain.ClientEnrollment, error) {
	if r.Store == nil || r.ReadSetupToken == nil {
		return domain.ClientEnrollment{}, errCredentialReadNilDependency
	}
	var enrollment domain.ClientEnrollment
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		enrollment, err = tx.GetClientEnrollment(ctx, id)
		return err
	}); err != nil {
		return domain.ClientEnrollment{}, fmt.Errorf("credential read: %w", err)
	}
	if enrollment.HarnessClient != domain.HarnessClientClaudeCode ||
		enrollment.AuthMethod != domain.AuthMethodSetupToken {
		return domain.ClientEnrollment{}, ErrCredentialReadUnsupported
	}
	return enrollment, nil
}

func (r CredentialReader) read(
	ctx context.Context, enrollment domain.ClientEnrollmentID, ordinal int,
) (runnerio.SetupToken, error) {
	generation, err := r.currentGeneration(ctx, enrollment, ordinal)
	if err != nil {
		return runnerio.SetupToken{}, err
	}
	seen, err := r.ReadSetupToken(ctx, generation.AuthStoreVolume)
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("credential read: %w", err)
	}
	recorded := generation.StoreManifestDigest
	if recorded == nil || (*recorded != seen.TokenDigest && *recorded != seen.TreeDigest) {
		return runnerio.SetupToken{}, ErrCredentialReadDigestMismatch
	}
	return seen.Token, nil
}

func (r CredentialReader) currentGeneration(
	ctx context.Context, enrollment domain.ClientEnrollmentID, ordinal int,
) (domain.EnrollmentGeneration, error) {
	var generation domain.EnrollmentGeneration
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		generation, err = tx.CurrentEnrollmentGeneration(ctx, enrollment)
		return err
	}); err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("credential read: %w", err)
	}
	if generation.Ordinal != ordinal {
		return domain.EnrollmentGeneration{}, ErrCredentialReadGenerationChanged
	}
	return generation, nil
}

func (r CredentialReader) releaseHold(ctx context.Context, hold domain.AuthStoreReadHold) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = r.Store.WriteInternal(releaseCtx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreReadHold(
			releaseCtx, hold.AuthIdentityID, hold.Holder, hold.AcquiredAt, r.Now())
	})
}

func wrapCredentialRead(err error) error {
	if errors.Is(err, ErrCredentialReadHoldEnded) || errors.Is(err, ErrCredentialReadGenerationChanged) {
		return err
	}
	return fmt.Errorf("credential read: %w", err)
}

func newCredentialReadHolder() (domain.InvocationID, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", errors.New("credential read: mint the read hold's holder")
	}
	return domain.InvocationID("judgment-credential-read-" + hex.EncodeToString(token[:])), nil
}
