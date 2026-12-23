package credential

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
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
	ReadSetupToken func(ctx context.Context, volume string) (runnerio.SetupTokenRead, error)
	HostTokens     *claudetoken.Store
	Now            func() time.Time
	HoldDuration   time.Duration
	Logger         *slog.Logger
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
	holder, err := NewCredentialReadHolder()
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
	defer r.ReleaseHold(ctx, hold)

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
	recorded := generation.StoreManifestDigest
	if r.HostTokens != nil && recorded != nil {
		token, reason, ok := r.readHostToken(generation.AuthStoreVolume, *recorded)
		if ok {
			return token, nil
		}
		if r.Logger != nil {
			r.Logger.Info("claude token not usable from the host store",
				"enrollment", enrollment, "generation", ordinal, "reason", reason)
		}
	}
	seen, err := r.ReadSetupToken(ctx, generation.AuthStoreVolume)
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("credential read of enrollment %s generation %d: %w",
			enrollment, ordinal, err)
	}
	if recorded == nil || (*recorded != seen.TokenDigest && *recorded != seen.TreeDigest) {
		return runnerio.SetupToken{}, ErrCredentialReadDigestMismatch
	}
	if r.HostTokens != nil {
		if err := r.HostTokens.Write(
			generation.AuthStoreVolume, seen.Token.Reveal(), []domain.Digest{seen.TokenDigest, seen.TreeDigest},
		); err != nil {
			if r.Logger != nil {
				r.Logger.Warn("claude token not copied to the host store",
					"enrollment", enrollment, "generation", ordinal, "error", err)
			}
		} else if r.Logger != nil {
			r.Logger.Info("claude token copied to the host store",
				"enrollment", enrollment, "generation", ordinal)
		}
	}
	return seen.Token, nil
}

func (r CredentialReader) readHostToken(
	volume string, recorded domain.Digest,
) (runnerio.SetupToken, string, bool) {
	entry, err := r.HostTokens.Read(volume)
	if err != nil {
		switch {
		case errors.Is(err, claudetoken.ErrAbsent):
			return runnerio.SetupToken{}, "absent", false
		case errors.Is(err, claudetoken.ErrDamaged):
			return runnerio.SetupToken{}, "damaged", false
		default:
			return runnerio.SetupToken{}, "unreadable", false
		}
	}
	if !entry.Matches(recorded) {
		return runnerio.SetupToken{}, "not_matching", false
	}
	token, err := runnerio.NewSetupToken(entry.Token)
	if err != nil {
		return runnerio.SetupToken{}, "damaged", false
	}
	return token, "", true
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

func (r CredentialReader) ReleaseHold(ctx context.Context, hold domain.AuthStoreReadHold) {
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

func NewCredentialReadHolder() (domain.InvocationID, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", errors.New("credential read: mint the read hold's holder")
	}
	return domain.InvocationID("judgment-credential-read-" + hex.EncodeToString(token[:])), nil
}
