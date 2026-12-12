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

const codexProbeCredentialReadHold = 30 * time.Second

var ErrCodexProbeCredentialUnsupported = errors.New(
	"codex probe credential read: the enrollment is not a Codex CLI OAuth enrollment")

var errCodexProbeCredentialNilDependency = errors.New("credential read: nil dependency")

type CodexProbeCredentialReader struct {
	Store     *store.Store
	InputRoot string
	Now       func() time.Time
}

func (r CodexProbeCredentialReader) Read(
	ctx context.Context, id domain.ClientEnrollmentID,
) (ward.LineupProbeCredential, error) {
	if r.Store == nil || r.Now == nil || r.InputRoot == "" {
		return ward.LineupProbeCredential{}, errCodexProbeCredentialNilDependency
	}
	var enrollment domain.ClientEnrollment
	if err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		enrollment, err = tx.GetClientEnrollment(ctx, id)
		return err
	}); err != nil {
		return ward.LineupProbeCredential{}, fmt.Errorf("codex probe credential read: %w", err)
	}
	if enrollment.HarnessClient != domain.HarnessClientCodexCLI || enrollment.AuthMethod != domain.AuthMethodOAuth {
		return ward.LineupProbeCredential{}, ErrCodexProbeCredentialUnsupported
	}
	holder, err := credential.NewCredentialReadHolder()
	if err != nil {
		return ward.LineupProbeCredential{}, err
	}
	acquiredAt := r.Now()
	var (
		hold       domain.AuthStoreReadHold
		generation domain.EnrollmentGeneration
	)
	err = r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		hold, err = tx.AcquireAuthStoreReadHold(
			ctx, enrollment.AuthIdentityID, holder, acquiredAt, acquiredAt.Add(codexProbeCredentialReadHold))
		if err != nil {
			return err
		}
		generation, err = tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
		return err
	})
	if errors.Is(err, store.ErrLeaseHeld) {
		return ward.LineupProbeCredential{}, credential.ErrCredentialReadMutationLeaseLive
	}
	if err != nil {
		return ward.LineupProbeCredential{}, fmt.Errorf("codex probe credential read: %w", err)
	}
	defer credential.CredentialReader{Store: r.Store, Now: r.Now}.ReleaseHold(ctx, hold)

	snapshot, err := ward.ReviewSnapshotProbeCredential(
		domain.HarnessClientCodexCLI, runnerio.CodexAuthSubscription, r.InputRoot, generation.AuthStoreVolume, r.Now())
	if err != nil {
		return ward.LineupProbeCredential{}, fmt.Errorf("codex probe credential read: %w", err)
	}
	if !hold.HeldAt(r.Now()) {
		return ward.LineupProbeCredential{}, credential.ErrCredentialReadHoldEnded
	}
	return snapshot, nil
}
